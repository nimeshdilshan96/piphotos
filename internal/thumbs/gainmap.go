package thumbs

import (
	"bytes"
	"encoding/binary"
	"image"
	"io"
	"math"
	"os"

	"github.com/gen2brain/h265/heic"
	"github.com/rwcarlsen/goexif/exif"
	xdraw "golang.org/x/image/draw"
)

const appleGainMap = "urn:com:apple:photo:2020:aux:hdrgainmap\x00"

var be = binary.BigEndian

// appleGainMapPreview adds the Apple gain map to an already-resized SDR
// preview. The base image's Display P3 or sRGB transfer curve is kept.
func appleGainMapPreview(path string, preview *image.RGBA) {
	f, err := os.Open(path)
	if err != nil {
		return
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil {
		return
	}
	reader := io.NewSectionReader(f, 0, info.Size())
	meta, metaOffset := readHEICMeta(reader, info.Size())
	offset, patch := gainMapPrimary(meta)
	patchOffset := metaOffset + int64(offset)
	if patch == nil {
		return
	}
	reader.Seek(0, io.SeekStart)
	raw, err := heic.RawExif(reader)
	if err != nil {
		return
	}
	headroom := appleHeadroom(raw)
	if headroom <= 1 {
		return
	}
	gain, err := heic.Decode(io.NewSectionReader(primaryOverride{f, patchOffset, patch}, 0, info.Size()),
		heic.Options{AutoRotate: true, FrameSizeLimit: 4_000_000})
	if err != nil {
		return
	}
	// Some encoders do not copy the primary's rotation onto the gain map.
	// Skip an incompatible map instead of applying it in the wrong position.
	gb, pb := gain.Bounds(), preview.Bounds()
	ratio := float64(gb.Dx()*pb.Dy()) / float64(gb.Dy()*pb.Dx())
	if ratio < 0.98 || ratio > 1.02 {
		return
	}
	mapPixels := image.NewGray(pb)
	xdraw.BiLinear.Scale(mapPixels, pb, gain, gb, xdraw.Src, nil)

	// Give SDR previews a half stop of gain before clipping to SDR white.
	// Weight the gain in log space, so photos with more headroom use less
	// of it on the same output.
	weight := min(1, 0.5/math.Log2(headroom))
	var levels [256][256]uint8
	for g := range levels {
		v := float64(g) / 255
		linearGain := v / 4.5
		if v >= 0.081 {
			linearGain = math.Pow((v+0.099)/1.099, 1/0.45)
		}
		factor := math.Pow(1+(headroom-1)*linearGain, weight)
		for c := range levels[g] {
			s := float64(c) / 255
			linear := s / 12.92
			if s > 0.04045 {
				linear = math.Pow((s+0.055)/1.055, 2.4)
			}
			linear = min(1, linear*factor)
			s = linear * 12.92
			if linear > 0.0031308 {
				s = 1.055*math.Pow(linear, 1/2.4) - 0.055
			}
			levels[g][c] = uint8(math.Round(s * 255))
		}
	}
	for y := range pb.Dy() {
		for x := range pb.Dx() {
			p := preview.PixOffset(x+pb.Min.X, y+pb.Min.Y)
			table := &levels[mapPixels.GrayAt(x+pb.Min.X, y+pb.Min.Y).Y]
			preview.Pix[p] = table[preview.Pix[p]]
			preview.Pix[p+1] = table[preview.Pix[p+1]]
			preview.Pix[p+2] = table[preview.Pix[p+2]]
		}
	}
}

func appleHeadroom(raw []byte) float64 {
	data, err := exif.Decode(bytes.NewReader(raw))
	if err != nil {
		return 1
	}
	note, err := data.Get(exif.MakerNote)
	if err != nil || len(note.Val) < 16 || string(note.Val[:14]) != "Apple iOS\x00\x00\x01MM" {
		return 1
	}
	b := note.Val
	count := int(be.Uint16(b[14:]))
	tags := make(map[uint16]float64, 2)
	for i := 16; count > 0 && i+12 <= len(b); i, count = i+12, count-1 {
		id := be.Uint16(b[i:])
		if (id != 33 && id != 48) || be.Uint16(b[i+2:]) != 10 || be.Uint32(b[i+4:]) != 1 {
			continue
		}
		off := uint64(be.Uint32(b[i+8:]))
		if off+8 > uint64(len(b)) {
			continue
		}
		n, d := int32(be.Uint32(b[off:])), int32(be.Uint32(b[off+4:]))
		if d != 0 {
			tags[id] = float64(n) / float64(d)
		}
	}
	if len(tags) != 2 {
		return 1
	}
	a, b48 := tags[33], tags[48]
	var stops float64
	switch {
	case a < 1 && b48 <= 0.01:
		stops = 1.8 - 20*b48
	case a < 1:
		stops = 1.601 - 0.101*b48
	case b48 <= 0.01:
		stops = 3 - 70*b48
	default:
		stops = 2.303 - 0.303*b48
	}
	return math.Exp2(max(0, min(stops, 4)))
}

// Point the decoder at the auxiliary item by replacing the primary-image
// ID in a read-only view. The original file and all item offsets stay intact.
type primaryOverride struct {
	io.ReaderAt
	offset int64
	patch  []byte
}

func (r primaryOverride) ReadAt(p []byte, off int64) (int, error) {
	n, err := r.ReaderAt.ReadAt(p, off)
	for i, b := range r.patch {
		if j := r.offset + int64(i) - off; j >= 0 && j < int64(n) {
			p[j] = b
		}
	}
	return n, err
}

func gainMapPrimary(meta []byte) (int, []byte) {
	if len(meta) < 4 {
		return 0, nil
	}
	pitm, pitmOffset := locateBox(meta[4:], "pitm")
	iref := childBox(meta[4:], "iref")
	iprp := childBox(meta[4:], "iprp")
	ipco := childBox(iprp, "ipco")
	ipma := childBox(iprp, "ipma")
	if len(pitm) < 6 || len(iref) < 4 || len(ipma) < 8 || pitm[0] > 1 || iref[0] > 1 {
		return 0, nil
	}
	pwidth, rwidth := 2+2*int(pitm[0]), 2+2*int(iref[0])
	if len(pitm) < 4+pwidth {
		return 0, nil
	}
	primary := itemID(pitm[4:], pwidth)
	for i := 1; len(ipco) >= 8; i++ {
		size, typ, header := boxHeader(ipco)
		if size < header || size > len(ipco) {
			break
		}
		if typ == "auxC" && size >= header+4 && bytes.HasPrefix(ipco[header+4:size], []byte(appleGainMap)) {
			if id := associatedGainItem(ipma, iref[4:], i, primary, rwidth); id != 0 {
				if pwidth == 2 && id > 65535 {
					return 0, nil
				}
				b := be.AppendUint32(nil, id)
				return 4 + pitmOffset + 4, b[4-pwidth:]
			}
		}
		ipco = ipco[size:]
	}
	return 0, nil
}

func readHEICMeta(r io.ReaderAt, length int64) ([]byte, int64) {
	var header [16]byte
	for offset := int64(0); offset <= length-8; {
		if _, err := r.ReadAt(header[:8], offset); err != nil {
			break
		}
		size, width := uint64(be.Uint32(header[:4])), uint64(8)
		switch size {
		case 0:
			size = uint64(length - offset)
		case 1:
			if _, err := r.ReadAt(header[8:], offset+8); err != nil {
				return nil, 0
			}
			size, width = be.Uint64(header[8:]), 16
		}
		if size < width || size > uint64(length-offset) {
			break
		}
		if string(header[4:8]) == "meta" {
			if size-width > 4<<20 {
				break
			}
			start := offset + int64(width)
			data := make([]byte, size-width)
			if _, err := r.ReadAt(data, start); err != nil {
				break
			}
			return data, start
		}
		offset += int64(size)
	}
	return nil, 0
}

func locateBox(data []byte, name string) ([]byte, int) {
	for offset := 0; len(data) >= 8; {
		size, typ, header := boxHeader(data)
		if size < header || size > len(data) {
			break
		}
		if typ == name {
			return data[header:size], offset + header
		}
		offset += size
		data = data[size:]
	}
	return nil, 0
}

func itemID(data []byte, width int) uint32 {
	if width == 2 {
		return uint32(be.Uint16(data))
	}
	return be.Uint32(data)
}

func associatedGainItem(ipma, refs []byte, property int, primary uint32, rwidth int) uint32 {
	if ipma[0] > 1 {
		return 0
	}
	idWidth, assocWidth := 2+2*int(ipma[0]), 1+int(ipma[3]&1)
	count := be.Uint32(ipma[4:])
	for data := ipma[8:]; count > 0 && len(data) > idWidth; count-- {
		id := itemID(data, idWidth)
		n := int(data[idWidth])
		data = data[idWidth+1:]
		if len(data) < n*assocWidth {
			break
		}
		for i := 0; i < n; i++ {
			a := int(data[i*assocWidth] & 127)
			if assocWidth == 2 {
				a = int(be.Uint16(data[i*2:]) & 32767)
			}
			if a == property && isAuxiliaryOf(refs, id, primary, rwidth) {
				return id
			}
		}
		data = data[n*assocWidth:]
	}
	return 0
}

func isAuxiliaryOf(refs []byte, id, primary uint32, width int) bool {
	for len(refs) >= 8 {
		size, typ, header := boxHeader(refs)
		if size < header || size > len(refs) {
			return false
		}
		data := refs[header:size]
		refs = refs[size:]
		if typ != "auxl" || len(data) < width+2 || itemID(data, width) != id {
			continue
		}
		count := int(be.Uint16(data[width:]))
		data = data[width+2:]
		for ; count > 0 && len(data) >= width; count-- {
			if itemID(data, width) == primary {
				return true
			}
			data = data[width:]
		}
	}
	return false
}
