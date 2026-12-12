package thumbs

import "image"

// Orient applies an EXIF orientation (1–8) to img, returning an upright
// copy. Orientation 1, or an unknown value, returns img unchanged.
//
// EXIF orientations, by what the stored pixels need to look right:
//
//	1 none            5 transpose (flip about the main diagonal)
//	2 flip horizontal 6 rotate 90° clockwise
//	3 rotate 180°     7 transverse (flip about the anti-diagonal)
//	4 flip vertical   8 rotate 90° counter-clockwise
func Orient(img *image.RGBA, orientation int) *image.RGBA {
	if orientation < 2 || orientation > 8 {
		return img
	}
	b := img.Bounds()
	w, h := b.Dx(), b.Dy()
	dw, dh := w, h
	if orientation >= 5 {
		dw, dh = h, w
	}
	dst := image.NewRGBA(image.Rect(0, 0, dw, dh))
	for y := 0; y < h; y++ {
		src := img.Pix[(y)*img.Stride : y*img.Stride+w*4]
		for x := 0; x < w; x++ {
			var dx, dy int
			switch orientation {
			case 2:
				dx, dy = w-1-x, y
			case 3:
				dx, dy = w-1-x, h-1-y
			case 4:
				dx, dy = x, h-1-y
			case 5:
				dx, dy = y, x
			case 6:
				dx, dy = h-1-y, x
			case 7:
				dx, dy = h-1-y, w-1-x
			case 8:
				dx, dy = y, w-1-x
			}
			o := dy*dst.Stride + dx*4
			copy(dst.Pix[o:o+4], src[x*4:x*4+4])
		}
	}
	return dst
}
