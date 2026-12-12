package thumbs

import (
	"image"
	"image/color"
	"image/draw"

	xdraw "golang.org/x/image/draw"
)

// Resize scales img so its long edge is at most edge, flattening any alpha
// onto white, then applies the EXIF orientation carried by an orientedImage.
// It never upscales.
func Resize(img image.Image, edge int) *image.RGBA {
	orientation := 1
	if o, ok := img.(orientedImage); ok {
		img, orientation = o.Image, o.orientation
	}
	b := img.Bounds()
	dw, dh := fitLong(b.Dx(), b.Dy(), edge)
	return Orient(resizeArea(img, dw, dh), orientation)
}

// Scale makes the thumbnail for size: upright, alpha flattened, never
// upscaled. Most of the reduction is done by resizeArea, which streams and
// needs almost no memory. When it is affordable the last 2× is done with
// Catmull-Rom, which is noticeably sharper than area averaging.
func Scale(img image.Image, size Size) *image.RGBA {
	orientation := 1
	if o, ok := img.(orientedImage); ok {
		img, orientation = o.Image, o.orientation
	}
	b := img.Bounds()
	sw, sh := b.Dx(), b.Dy()
	dw, dh := size.Fit(sw, sh)

	// x/image/draw's kernel scalers allocate dw × source height × 32 bytes,
	// so only use one on a modest intermediate image.
	iw, ih := min(sw, 2*dw), min(sh, 2*dh)
	const maxKernelScratch = 24 << 20
	if (iw > dw || ih > dh) && dw*ih*32 <= maxKernelScratch {
		mid := image.Image(img)
		if iw < sw || ih < sh {
			mid = resizeArea(img, iw, ih)
		}
		dst := image.NewRGBA(image.Rect(0, 0, dw, dh))
		draw.Draw(dst, dst.Bounds(), image.White, image.Point{}, draw.Src)
		xdraw.CatmullRom.Scale(dst, dst.Bounds(), mid, mid.Bounds(), xdraw.Over, nil)
		return Orient(dst, orientation)
	}
	return Orient(resizeArea(img, dw, dh), orientation)
}

// fitLong returns w×h shrunk so the long edge is at most edge.
func fitLong(w, h, edge int) (int, int) {
	long := max(w, h)
	if long <= edge {
		return w, h
	}
	if w >= h {
		return edge, max(1, (h*edge+long/2)/long)
	}
	return max(1, (w*edge+long/2)/long), edge
}

// resizeArea is an area-averaging (box) resampler that streams the source
// one row at a time, so beyond the output it needs only a few rows of
// scratch memory. golang.org/x/image/draw's kernel scalers allocate a
// float64 buffer of destination width × source height (about 155 MB for
// 12 MP → 1600 px), which a 1 GB Pi cannot afford.
func resizeArea(img image.Image, dw, dh int) *image.RGBA {
	b := img.Bounds()
	sw, sh := b.Dx(), b.Dy()
	dst := image.NewRGBA(image.Rect(0, 0, dw, dh))
	if sw == 0 || sh == 0 {
		return dst
	}

	read := rowReader(img)
	hx := spans(sw, dw)
	srcRow := make([]uint8, sw*3)
	hrow := make([]float32, dw*3) // current source row, resampled horizontally
	acc := make([]float32, dw*3)  // weighted sum for the current output row

	scaleY := float64(sh) / float64(dh)
	lastRow := -1
	for dy := 0; dy < dh; dy++ {
		y0 := float64(dy) * scaleY
		y1 := y0 + scaleY
		clear(acc)
		for sy := int(y0); sy < sh && float64(sy) < y1; sy++ {
			w := float32((min(y1, float64(sy+1)) - max(y0, float64(sy))) / scaleY)
			if w <= 0 {
				continue
			}
			if sy != lastRow {
				read(b.Min.Y+sy, srcRow)
				hx.apply(srcRow, hrow)
				lastRow = sy
			}
			for i, v := range hrow {
				acc[i] += w * v
			}
		}
		out := dst.Pix[dy*dst.Stride:]
		for x := 0; x < dw; x++ {
			out[x*4+0] = clamp8(acc[x*3+0])
			out[x*4+1] = clamp8(acc[x*3+1])
			out[x*4+2] = clamp8(acc[x*3+2])
			out[x*4+3] = 0xff
		}
	}
	return dst
}

func clamp8(v float32) uint8 {
	v += 0.5
	if v <= 0 {
		return 0
	}
	if v >= 255 {
		return 255
	}
	return uint8(v)
}

// hspans holds, for each output column, the source columns it covers and
// their weights.
type hspans struct {
	src    []int32 // first source column
	start  []int32 // offset into weight
	count  []int32
	weight []float32
}

func spans(sw, dw int) hspans {
	h := hspans{src: make([]int32, dw), start: make([]int32, dw), count: make([]int32, dw)}
	scale := float64(sw) / float64(dw)
	for dx := 0; dx < dw; dx++ {
		x0 := float64(dx) * scale
		x1 := x0 + scale
		h.src[dx] = int32(x0)
		h.start[dx] = int32(len(h.weight))
		for sx := int(x0); sx < sw && float64(sx) < x1; sx++ {
			w := (min(x1, float64(sx+1)) - max(x0, float64(sx))) / scale
			if w <= 0 {
				continue
			}
			h.weight = append(h.weight, float32(w))
			h.count[dx]++
		}
	}
	return h
}

func (h hspans) apply(src []uint8, dst []float32) {
	for dx := range h.start {
		sx := int(h.src[dx])
		ws := h.weight[h.start[dx] : h.start[dx]+h.count[dx]]
		var r, g, b float32
		for i, w := range ws {
			p := src[(sx+i)*3:]
			r += w * float32(p[0])
			g += w * float32(p[1])
			b += w * float32(p[2])
		}
		dst[dx*3+0], dst[dx*3+1], dst[dx*3+2] = r, g, b
	}
}

// rowReader returns a function that writes source row y as opaque RGB
// (alpha flattened onto white) into out, with fast paths for the image
// types the decoders produce.
func rowReader(img image.Image) func(y int, out []uint8) {
	b := img.Bounds()
	switch m := img.(type) {
	case *image.YCbCr: // JPEG
		return func(y int, out []uint8) {
			for x := 0; x < b.Dx(); x++ {
				yi := m.YOffset(b.Min.X+x, y)
				ci := m.COffset(b.Min.X+x, y)
				r, g, bl := color.YCbCrToRGB(m.Y[yi], m.Cb[ci], m.Cr[ci])
				out[x*3], out[x*3+1], out[x*3+2] = r, g, bl
			}
		}
	case *image.NRGBA: // HEIC, PNG
		return func(y int, out []uint8) {
			row := m.Pix[m.PixOffset(b.Min.X, y):]
			for x := 0; x < b.Dx(); x++ {
				p := row[x*4:]
				a := uint32(p[3])
				for c := 0; c < 3; c++ {
					out[x*3+c] = uint8((uint32(p[c])*a + 255*(255-a) + 127) / 255)
				}
			}
		}
	case *image.RGBA: // premultiplied
		return func(y int, out []uint8) {
			row := m.Pix[m.PixOffset(b.Min.X, y):]
			for x := 0; x < b.Dx(); x++ {
				p := row[x*4:]
				pad := 255 - p[3]
				out[x*3], out[x*3+1], out[x*3+2] = p[0]+pad, p[1]+pad, p[2]+pad
			}
		}
	case *image.NRGBA64: // 10-bit HEIC
		return func(y int, out []uint8) {
			row := m.Pix[m.PixOffset(b.Min.X, y):]
			for x := 0; x < b.Dx(); x++ {
				p := row[x*8:]
				a := uint32(p[6])<<8 | uint32(p[7])
				for c := 0; c < 3; c++ {
					v := uint32(p[c*2])<<8 | uint32(p[c*2+1])
					out[x*3+c] = uint8(((v*a + 0xffff*(0xffff-a)) / 0xffff) >> 8)
				}
			}
		}
	default:
		return func(y int, out []uint8) {
			for x := 0; x < b.Dx(); x++ {
				r, g, bl, a := img.At(b.Min.X+x, y).RGBA() // premultiplied, 16-bit
				pad := 0xffff - a
				out[x*3], out[x*3+1], out[x*3+2] = uint8((r+pad)>>8), uint8((g+pad)>>8), uint8((bl+pad)>>8)
			}
		}
	}
}
