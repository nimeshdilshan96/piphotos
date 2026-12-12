package thumbs

import (
	"bufio"
	"bytes"
	"compress/zlib"
	"encoding/binary"
	"io"
	"os"
	"sort"

	"piphotos/internal/library"
)

// Colour profiles.
//
// Thumbnails keep the pixel values of the original, which are only
// meaningful in the original's colour space. iPhone photos are Display P3,
// so without the profile a browser reads them as sRGB and they look dull.
// The original's ICC profile is therefore copied into each thumbnail.

const maxICC = 1 << 20 // anything bigger is not a display profile

// validICC checks the fixed "acsp" signature of an ICC profile header.
func validICC(b []byte) []byte {
	if len(b) < 132 || len(b) > maxICC || string(b[36:40]) != "acsp" {
		return nil
	}
	return b
}

// readICC returns the ICC profile embedded in an original, or nil. It reads
// only the file's headers.
func readICC(path string, format library.Format) []byte {
	f, err := os.Open(path)
	if err != nil {
		return nil
	}
	defer f.Close()
	r := bufio.NewReader(f)
	var icc []byte
	switch format {
	case library.JPEG:
		icc = jpegICC(r)
	case library.PNG:
		icc = pngICC(r)
	case library.WebP:
		icc = webpICC(r)
	case library.HEIC:
		icc = heicICC(r)
	}
	return validICC(icc)
}

// jpegICC reassembles the APP2 "ICC_PROFILE" chunks, which may be split
// across several segments numbered 1..n.
func jpegICC(r *bufio.Reader) []byte {
	var soi [2]byte
	if _, err := io.ReadFull(r, soi[:]); err != nil || soi != [2]byte{0xFF, 0xD8} {
		return nil
	}
	type chunk struct {
		seq  int
		data []byte
	}
	var chunks []chunk
	for {
		var m [4]byte
		if _, err := io.ReadFull(r, m[:2]); err != nil || m[0] != 0xFF {
			break
		}
		for m[1] == 0xFF { // fill bytes
			b, err := r.ReadByte()
			if err != nil {
				return nil
			}
			m[1] = b
		}
		marker := m[1]
		if marker == 0xD9 || marker == 0xDA || (marker >= 0xC0 && marker <= 0xCF && marker != 0xC4 && marker != 0xC8 && marker != 0xCC) {
			break // end of headers: EOI, SOS or a frame header
		}
		if marker == 0x01 || (marker >= 0xD0 && marker <= 0xD7) {
			continue // standalone markers carry no length
		}
		if _, err := io.ReadFull(r, m[2:]); err != nil {
			break
		}
		n := int(binary.BigEndian.Uint16(m[2:])) - 2
		if n < 0 {
			break
		}
		if marker != 0xE2 {
			if _, err := r.Discard(n); err != nil {
				break
			}
			continue
		}
		seg := make([]byte, n)
		if _, err := io.ReadFull(r, seg); err != nil {
			break
		}
		const sig = "ICC_PROFILE\x00"
		if len(seg) > len(sig)+2 && string(seg[:len(sig)]) == sig {
			chunks = append(chunks, chunk{int(seg[len(sig)]), seg[len(sig)+2:]})
		}
	}
	if len(chunks) == 0 {
		return nil
	}
	sort.Slice(chunks, func(i, j int) bool { return chunks[i].seq < chunks[j].seq })
	var out []byte
	for _, c := range chunks {
		out = append(out, c.data...)
		if len(out) > maxICC {
			return nil
		}
	}
	return out
}

// pngICC reads the zlib-compressed iCCP chunk.
func pngICC(r *bufio.Reader) []byte {
	var sig [8]byte
	if _, err := io.ReadFull(r, sig[:]); err != nil || string(sig[:]) != "\x89PNG\r\n\x1a\n" {
		return nil
	}
	for {
		var h [8]byte
		if _, err := io.ReadFull(r, h[:]); err != nil {
			return nil
		}
		n := int(binary.BigEndian.Uint32(h[:4]))
		typ := string(h[4:])
		if typ == "IDAT" || typ == "IEND" || n > maxICC {
			return nil
		}
		if typ != "iCCP" {
			if _, err := r.Discard(n + 4); err != nil { // data + CRC
				return nil
			}
			continue
		}
		data := make([]byte, n)
		if _, err := io.ReadFull(r, data); err != nil {
			return nil
		}
		// profile name, NUL, compression method (0 = zlib), data
		i := bytes.IndexByte(data, 0)
		if i < 0 || i+2 > len(data) || data[i+1] != 0 {
			return nil
		}
		zr, err := zlib.NewReader(bytes.NewReader(data[i+2:]))
		if err != nil {
			return nil
		}
		defer zr.Close()
		out, err := io.ReadAll(io.LimitReader(zr, maxICC+1))
		if err != nil {
			return nil
		}
		return out
	}
}

// webpICC reads the ICCP chunk of an extended (VP8X) WebP.
func webpICC(r *bufio.Reader) []byte {
	var h [12]byte
	if _, err := io.ReadFull(r, h[:]); err != nil || string(h[:4]) != "RIFF" || string(h[8:]) != "WEBP" {
		return nil
	}
	for {
		var c [8]byte
		if _, err := io.ReadFull(r, c[:]); err != nil {
			return nil
		}
		n := int(binary.LittleEndian.Uint32(c[4:]))
		typ := string(c[:4])
		if typ == "VP8 " || typ == "VP8L" || n > maxICC {
			return nil // image data comes after any ICCP chunk
		}
		if typ == "ICCP" {
			out := make([]byte, n)
			if _, err := io.ReadFull(r, out); err != nil {
				return nil
			}
			return out
		}
		if _, err := r.Discard(n + n&1); err != nil { // chunks are padded to even
			return nil
		}
	}
}

// heicICC walks meta → iprp → ipco to the first colour property that holds
// an ICC profile ("colr" of type "prof" or "rICC"). In iPhone files the
// primary image and its thumbnail share one Display P3 profile.
func heicICC(r *bufio.Reader) []byte {
	// The meta box sits before the image data; never read more than this.
	lr := &io.LimitedReader{R: r, N: 4 << 20}
	meta := findBox(lr, "meta")
	if meta == nil || len(meta) < 4 {
		return nil
	}
	iprp := childBox(meta[4:], "iprp") // meta is a full box: skip version/flags
	ipco := childBox(iprp, "ipco")
	for b := ipco; len(b) >= 8; {
		size, typ, hdr := boxHeader(b)
		if size < hdr || size > len(b) {
			return nil
		}
		if typ == "colr" && size >= hdr+4 {
			kind := string(b[hdr : hdr+4])
			if kind == "prof" || kind == "rICC" {
				return bytes.Clone(b[hdr+4 : size])
			}
		}
		b = b[size:]
	}
	return nil
}

// boxHeader parses an ISOBMFF box header at the start of b.
func boxHeader(b []byte) (size int, typ string, hdr int) {
	size = int(binary.BigEndian.Uint32(b[:4]))
	typ = string(b[4:8])
	hdr = 8
	switch size {
	case 0:
		size = len(b)
	case 1:
		if len(b) < 16 {
			return 0, typ, 16
		}
		size = int(binary.BigEndian.Uint64(b[8:16]))
		hdr = 16
	}
	return size, typ, hdr
}

// findBox reads top-level boxes from r and returns the body of the first
// one named typ.
func findBox(r io.Reader, typ string) []byte {
	for {
		var h [8]byte
		if _, err := io.ReadFull(r, h[:]); err != nil {
			return nil
		}
		size := uint64(binary.BigEndian.Uint32(h[:4]))
		hdr := uint64(8)
		if size == 1 {
			var l [8]byte
			if _, err := io.ReadFull(r, l[:]); err != nil {
				return nil
			}
			size, hdr = binary.BigEndian.Uint64(l[:]), 16
		}
		if size < hdr { // includes size 0, "to end of file"
			return nil
		}
		body := size - hdr
		if string(h[4:]) == typ {
			if body > 4<<20 {
				return nil
			}
			b := make([]byte, body)
			if _, err := io.ReadFull(r, b); err != nil {
				return nil
			}
			return b
		}
		if _, err := io.CopyN(io.Discard, r, int64(body)); err != nil {
			return nil
		}
	}
}

// childBox returns the body of the first box named typ inside b.
func childBox(b []byte, typ string) []byte {
	for len(b) >= 8 {
		size, t, hdr := boxHeader(b)
		if size < hdr || size > len(b) {
			return nil
		}
		if t == typ {
			return b[hdr:size]
		}
		b = b[size:]
	}
	return nil
}

// withICC inserts APP2 ICC_PROFILE segments after the stamp comment, which
// must stay first so readStamp finds it.
func withICC(jpg []byte, icc []byte) []byte {
	if len(icc) == 0 {
		return jpg
	}
	// SOI + COM segment.
	at := 2
	if len(jpg) > 6 && jpg[2] == 0xFF && jpg[3] == 0xFE {
		at = 4 + int(binary.BigEndian.Uint16(jpg[4:6]))
	}
	const sig = "ICC_PROFILE\x00"
	const maxChunk = 65535 - 2 - len(sig) - 2
	count := (len(icc) + maxChunk - 1) / maxChunk
	if count > 255 {
		return jpg
	}
	out := make([]byte, 0, len(jpg)+len(icc)+count*18)
	out = append(out, jpg[:at]...)
	for i := 0; i < count; i++ {
		part := icc[i*maxChunk : min(len(icc), (i+1)*maxChunk)]
		n := 2 + len(sig) + 2 + len(part)
		out = append(out, 0xFF, 0xE2, byte(n>>8), byte(n))
		out = append(out, sig...)
		out = append(out, byte(i+1), byte(count))
		out = append(out, part...)
	}
	return append(out, jpg[at:]...)
}
