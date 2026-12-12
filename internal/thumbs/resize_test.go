package thumbs

import (
	"image"
	"image/color"
	"testing"
)

func TestResizeUniformAndSizes(t *testing.T) {
	src := image.NewNRGBA(image.Rect(0, 0, 4032, 3024))
	for i := 0; i < len(src.Pix); i += 4 {
		src.Pix[i], src.Pix[i+1], src.Pix[i+2], src.Pix[i+3] = 10, 120, 240, 255
	}
	for _, tc := range []struct{ edge, w, h int }{{1600, 1600, 1200}, {320, 320, 240}, {5000, 4032, 3024}} {
		out := Resize(src, tc.edge)
		if b := out.Bounds(); b.Dx() != tc.w || b.Dy() != tc.h {
			t.Errorf("edge %d: %v, want %dx%d", tc.edge, b, tc.w, tc.h)
			continue
		}
		for _, pt := range []image.Point{{0, 0}, {tc.w - 1, tc.h - 1}, {tc.w / 2, tc.h / 3}} {
			if c := out.RGBAAt(pt.X, pt.Y); c != (color.RGBA{10, 120, 240, 255}) {
				t.Errorf("edge %d: pixel %v = %v, want uniform colour preserved", tc.edge, pt, c)
			}
		}
	}
}

func TestResizeAveragesAndFlattensAlpha(t *testing.T) {
	// Alternating black and white columns average to mid grey.
	src := image.NewRGBA(image.Rect(0, 0, 200, 100))
	for y := 0; y < 100; y++ {
		for x := 0; x < 200; x++ {
			v := uint8(0)
			if x%2 == 1 {
				v = 255
			}
			src.SetRGBA(x, y, color.RGBA{v, v, v, 255})
		}
	}
	if c := Resize(src, 50).RGBAAt(10, 10); c.R < 125 || c.R > 130 {
		t.Errorf("averaged = %v, want ~128", c)
	}

	// Fully transparent becomes white, not black.
	clear := image.NewNRGBA(image.Rect(0, 0, 10, 10))
	if c := Resize(clear, 10).RGBAAt(5, 5); c != (color.RGBA{255, 255, 255, 255}) {
		t.Errorf("transparent = %v, want white", c)
	}

	// Non-zero bounds origin (sub-images) are handled.
	sub := src.SubImage(image.Rect(1, 0, 2, 100)).(*image.RGBA) // a white column
	if c := Resize(sub, 50).RGBAAt(0, 10); c.R != 255 {
		t.Errorf("sub-image = %v, want white", c)
	}
}

func TestResizeYCbCr(t *testing.T) {
	src := image.NewYCbCr(image.Rect(0, 0, 640, 480), image.YCbCrSubsampleRatio420)
	for i := range src.Y {
		src.Y[i] = 235
	}
	for i := range src.Cb {
		src.Cb[i], src.Cr[i] = 128, 128
	}
	out := Resize(src, 320)
	if c := out.RGBAAt(100, 100); c.R < 230 || c.G < 230 || c.B < 230 {
		t.Errorf("ycbcr = %v", c)
	}
}
