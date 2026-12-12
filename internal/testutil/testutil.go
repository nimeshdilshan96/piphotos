// Package testutil builds test images. It is only imported by tests.
package testutil

import (
	"bytes"
	"encoding/binary"
	"image"
	"image/color"
	"image/jpeg"
	"testing"
)

var (
	Red   = color.RGBA{220, 30, 30, 255}
	Green = color.RGBA{30, 200, 30, 255}
	Blue  = color.RGBA{30, 30, 220, 255}
)

// Landscape draws a w×h image: left half red, right half blue, with a green
// strip across the top fifth. Its orientation is recognisable after any
// rotation or flip.
func Landscape(w, h int) *image.RGBA {
	img := image.NewRGBA(image.Rect(0, 0, w, h))
	for y := 0; y < h; y++ {
		for x := 0; x < w; x++ {
			c := Red
			if x >= w/2 {
				c = Blue
			}
			if y < h/5 {
				c = Green
			}
			img.SetRGBA(x, y, c)
		}
	}
	return img
}

// JPEG encodes img, adding an EXIF block with the given orientation and
// DateTimeOriginal when orientation > 0.
func JPEG(t testing.TB, img image.Image, orientation int, dateTaken string) []byte {
	t.Helper()
	var buf bytes.Buffer
	if err := jpeg.Encode(&buf, img, &jpeg.Options{Quality: 95}); err != nil {
		t.Fatal(err)
	}
	if orientation <= 0 {
		return buf.Bytes()
	}
	b := buf.Bytes()
	out := append([]byte{}, b[:2]...)
	out = append(out, exifSegment(uint16(orientation), dateTaken)...)
	return append(out, b[2:]...)
}

// exifSegment builds an APP1 segment holding a big-endian TIFF with
// Orientation in IFD0 and DateTimeOriginal in the Exif sub-IFD.
func exifSegment(orientation uint16, dto string) []byte {
	be := binary.BigEndian
	var t bytes.Buffer
	w := func(v any) { binary.Write(&t, be, v) }
	t.WriteString("MM")
	w(uint16(42))
	w(uint32(8))
	// IFD0: Orientation, ExifIFDPointer.
	w(uint16(2))
	w(uint16(0x0112))
	w(uint16(3))
	w(uint32(1))
	w(orientation)
	w(uint16(0))
	exifOff := uint32(8 + 2 + 2*12 + 4)
	w(uint16(0x8769))
	w(uint16(4))
	w(uint32(1))
	w(exifOff)
	w(uint32(0))
	// Exif IFD: DateTimeOriginal.
	str := append([]byte(dto), 0)
	w(uint16(1))
	w(uint16(0x9003))
	w(uint16(2))
	w(uint32(len(str)))
	w(exifOff + 2 + 12 + 4)
	w(uint32(0))
	t.Write(str)

	payload := append([]byte("Exif\x00\x00"), t.Bytes()...)
	seg := []byte{0xFF, 0xE1, 0, 0}
	be.PutUint16(seg[2:], uint16(len(payload)+2))
	return append(seg, payload...)
}

// Near reports whether a pixel is close to c, allowing for JPEG loss.
func Near(img image.Image, x, y int, c color.RGBA) bool {
	r, g, b, _ := img.At(img.Bounds().Min.X+x, img.Bounds().Min.Y+y).RGBA()
	d := func(a uint32, b uint8) int {
		v := int(a>>8) - int(b)
		if v < 0 {
			v = -v
		}
		return v
	}
	return d(r, c.R) < 60 && d(g, c.G) < 60 && d(b, c.B) < 60
}
