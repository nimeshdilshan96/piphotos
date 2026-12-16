package thumbs

import (
	_ "embed"
	"encoding/binary"
	"image"
	"math"
)

// Standard sRGB output profile generated with LittleCMS cmsCreate_sRGBProfile.
//
//go:embed srgb.icc
var srgbICC []byte

// Convert the scaled, opaque preview in place. Untagged RGB is assumed
// sRGB. Retain unsupported profiles so colour-managed browsers can render
// them correctly instead of assigning the wrong primaries.
func toSRGB(img *image.RGBA, profile []byte) []byte {
	if len(profile) == 0 {
		return srgbICC
	}
	if validICC(profile) == nil || string(profile[16:24]) != "RGB XYZ " {
		return profile
	}
	var lut [3][256][3]float64
	// ICC PCS XYZ (D50) to linear sRGB, including D50 to D65 adaptation.
	matrix := [3][3]float64{{3.1338561, -1.6168667, -.4906146}, {-.9787684, 1.9161415, .033454}, {.0719453, -.2289914, 1.4052427}}
	for i, channel := range []string{"r", "g", "b"} {
		xyz := iccTag(profile, channel+"XYZ")
		curve := iccTag(profile, channel+"TRC")
		if len(xyz) < 20 || string(xyz[:4]) != "XYZ " {
			return profile
		}
		for v := range 256 {
			linear, ok := linearValue(curve, float64(v)/255)
			if !ok {
				return profile
			}
			for row, m := range matrix {
				for k, c := range m {
					lut[i][v][row] += linear * c * fixedICC(xyz[8+4*k:])
				}
			}
		}
	}
	for y := range img.Rect.Dy() {
		row := img.Pix[y*img.Stride:]
		for x := 0; x < img.Rect.Dx()*4; x += 4 {
			r, g, b := &lut[0][row[x]], &lut[1][row[x+1]], &lut[2][row[x+2]]
			for k := range 3 {
				v := min(1.0, max(0.0, r[k]+g[k]+b[k]))
				row[x+k] = srgbEncode[int(v*65535+.5)]
			}
		}
	}
	return srgbICC
}

var srgbEncode = func() [65536]byte {
	var table [65536]byte
	for i := range table {
		v := float64(i) / 65535
		if v <= .0031308 {
			v *= 12.92
		} else {
			v = 1.055*math.Pow(v, 1/2.4) - .055
		}
		table[i] = byte(v*255 + .5)
	}
	return table
}()

func iccTag(p []byte, name string) []byte {
	n := binary.BigEndian.Uint32(p[128:])
	if n > uint32((len(p)-132)/12) {
		return nil
	}
	for i := range int(n) {
		t := p[132+i*12:]
		if string(t[:4]) != name {
			continue
		}
		off, size := binary.BigEndian.Uint32(t[4:]), binary.BigEndian.Uint32(t[8:])
		if off > uint32(len(p)) || size > uint32(len(p))-off {
			return nil
		}
		return p[off : off+size]
	}
	return nil
}

func fixedICC(b []byte) float64 {
	return float64(int32(binary.BigEndian.Uint32(b))) / 65536
}

// ICC curveType and parametricCurveType decode encoded RGB into linear light.
func linearValue(t []byte, x float64) (float64, bool) {
	if len(t) < 12 {
		return 0, false
	}
	switch string(t[:4]) {
	case "curv":
		n := binary.BigEndian.Uint32(t[8:])
		if n > uint32((len(t)-12)/2) {
			return 0, false
		}
		if n == 0 {
			return x, true
		}
		if n == 1 {
			return math.Pow(x, float64(binary.BigEndian.Uint16(t[12:]))/256), true
		}
		pos := x * float64(n-1)
		i := min(int(pos), int(n)-2)
		a := float64(binary.BigEndian.Uint16(t[12+i*2:]))
		b := float64(binary.BigEndian.Uint16(t[14+i*2:]))
		return (a + (b-a)*(pos-float64(i))) / 65535, true
	case "para":
		kind := binary.BigEndian.Uint16(t[8:])
		counts := [...]int{1, 3, 4, 5, 7}
		if kind > 4 || len(t) < 12+4*counts[kind] {
			return 0, false
		}
		var p [7]float64
		for i := range counts[kind] {
			p[i] = fixedICC(t[12+4*i:])
		}
		g, a, b, c, d, e, f := p[0], p[1], p[2], p[3], p[4], p[5], p[6]
		if g <= 0 {
			return 0, false
		}
		if kind == 0 {
			return math.Pow(x, g), true
		}
		if kind <= 2 {
			return math.Pow(max(0.0, a*x+b), g) + c, true
		}
		if x < d {
			return c*x + f, true
		}
		v := math.Pow(a*x+b, g) + e
		return v, !math.IsNaN(v) && !math.IsInf(v, 0)
	}
	return 0, false
}
