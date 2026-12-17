package library

import (
	"bufio"
	"bytes"
	"encoding/binary"
	"errors"
	"io"
	"strings"
	"time"
)

// Metadata contains private extraction results. The HTTP API uses a separate
// projection of Photo and never returns these fields.
type Metadata struct {
	GPSState   string
	Latitude   float64
	Longitude  float64
	TimeSource string
	UTCOffset  *int
}

var errNoExif = errors.New("no EXIF")

// Find the EXIF APP1 specifically. JPEGs may have a preceding XMP APP1.
func jpegExif(r io.Reader) ([]byte, error) {
	b := bufio.NewReader(r)
	var head [4]byte
	if _, err := io.ReadFull(b, head[:2]); err != nil {
		return nil, err
	}
	for remaining := 1 << 20; remaining > 0; remaining -= 2 {
		if _, err := io.ReadFull(b, head[:2]); err != nil {
			return nil, err
		}
		if head[0] != 0xff {
			return nil, errors.New("invalid JPEG marker")
		}
		for head[1] == 0xff {
			id, err := b.ReadByte()
			if err != nil {
				return nil, err
			}
			remaining--
			if remaining <= 0 {
				return nil, errors.New("oversize JPEG metadata")
			}
			head[1] = id
		}
		if head[1] == 0xda || head[1] == 0xd9 {
			return nil, errNoExif
		}
		if _, err := io.ReadFull(b, head[2:]); err != nil {
			return nil, err
		}
		n := int(binary.BigEndian.Uint16(head[2:])) - 2
		if n < 0 || n >= remaining {
			return nil, errors.New("invalid JPEG segment size")
		}
		if head[1] == 0xe1 && n >= 6 {
			data, err := b.Peek(6)
			if err != nil {
				return nil, err
			}
			if bytes.Equal(data, []byte("Exif\x00\x00")) {
				body := make([]byte, n-6)
				if _, err := b.Discard(6); err != nil {
					return nil, err
				}
				if _, err := io.ReadFull(b, body); err != nil {
					return nil, err
				}
				return body, nil
			}
		}
		if _, err := b.Discard(n); err != nil {
			return nil, err
		}
		remaining -= n + 2
	}
	return nil, errors.New("oversize JPEG metadata")
}

type exifTIFF struct {
	data  []byte
	order binary.ByteOrder
}

type tiffEntry struct {
	kind  uint16
	count uint32
	data  []byte
}

func (t exifTIFF) directory(offset uint32) ([]byte, bool) {
	if uint64(offset)+2 > uint64(len(t.data)) {
		return nil, false
	}
	n := uint32(t.order.Uint16(t.data[offset:]))
	end := offset + 2 + n*12
	if end > uint32(len(t.data)) {
		return nil, false
	}
	return t.data[offset+2 : end], true
}

func (t exifTIFF) tag(dir []byte, id uint16) (tiffEntry, bool) {
	for len(dir) >= 12 {
		entry := dir[:12]
		dir = dir[12:]
		if t.order.Uint16(entry) != id {
			continue
		}
		tag := tiffEntry{kind: t.order.Uint16(entry[2:]), count: t.order.Uint32(entry[4:])}
		var size uint64
		switch tag.kind {
		case 2:
			size = uint64(tag.count)
		case 3:
			size = uint64(tag.count) * 2
		case 4:
			size = uint64(tag.count) * 4
		case 5:
			size = uint64(tag.count) * 8
		}
		if size > 0 && size <= 4 {
			tag.data = entry[8 : 8+size]
		} else if size > 4 {
			start := uint64(t.order.Uint32(entry[8:]))
			if start+size <= uint64(len(t.data)) {
				tag.data = t.data[start : start+size]
			}
		}
		return tag, true
	}
	return tiffEntry{}, false
}

func (t exifTIFF) subdirectory(dir []byte, id uint16) ([]byte, bool, bool) {
	ptr, exists := t.tag(dir, id)
	if ptr.kind != 4 || len(ptr.data) != 4 {
		return nil, exists, false
	}
	sub, ok := t.directory(t.order.Uint32(ptr.data))
	return sub, true, ok
}

func (t exifTIFF) ascii(dir []byte, id uint16) string {
	tag, _ := t.tag(dir, id)
	if tag.kind != 2 || len(tag.data) > 64 {
		return ""
	}
	return strings.TrimSpace(string(bytes.TrimRight(tag.data, "\x00")))
}

func (m *meta) applyExif(raw []byte, err error) int {
	if errors.Is(err, errNoExif) {
		m.details.GPSState = "missing"
		return 1
	}
	m.details.GPSState = "unreadable"
	if err != nil || len(raw) < 8 || len(raw) > 1<<20 {
		return 1
	}
	t := exifTIFF{data: raw}
	switch string(raw[:4]) {
	case "II*\x00":
		t.order = binary.LittleEndian
	case "MM\x00*":
		t.order = binary.BigEndian
	default:
		return 1
	}
	dir, ok := t.directory(t.order.Uint32(raw[4:]))
	if !ok {
		return 1
	}
	sub, _, _ := t.subdirectory(dir, 0x8769)
	date := t.ascii(sub, 0x9003)
	offset := t.ascii(sub, 0x9011)
	if date == "" {
		date = t.ascii(dir, 0x0132)
		offset = t.ascii(sub, 0x9010)
	}
	if parsed, err := time.ParseInLocation(exifLayout, date, time.Local); err == nil {
		m.taken, m.details.TimeSource = parsed, "exif"
		if zoned, err := time.Parse(exifLayout+" -07:00", date+" "+offset); err == nil {
			_, seconds := zoned.Zone()
			m.details.UTCOffset = &seconds
			m.taken = zoned
		}
	}

	gps, exists, valid := t.subdirectory(dir, 0x8825)
	switch {
	case !exists:
		m.details.GPSState = "missing"
	case valid:
		m.details.GPSState = "invalid"
		a, okA := t.coordinate(gps, 2, 1, "NS", 90)
		b, okB := t.coordinate(gps, 4, 3, "EW", 180)
		if okA && okB && (a != 0 || b != 0) {
			m.details.GPSState, m.details.Latitude, m.details.Longitude = "valid", a, b
		} else if len(gps) == 0 {
			m.details.GPSState = "missing"
		}
	}

	tag, _ := t.tag(dir, 0x0112)
	if tag.kind == 3 && len(tag.data) == 2 {
		value := int(t.order.Uint16(tag.data))
		if value >= 1 && value <= 8 {
			return value
		}
	}
	return 1
}

func (t exifTIFF) coordinate(dir []byte, id, refID uint16, allowed string, limit float64) (float64, bool) {
	ref := t.ascii(dir, refID)
	tag, _ := t.tag(dir, id)
	if len(ref) != 1 || !strings.Contains(allowed, ref) || tag.kind != 5 || len(tag.data) != 24 {
		return 0, false
	}
	var parts [3]float64
	for i := range parts {
		num, den := t.order.Uint32(tag.data[i*8:]), t.order.Uint32(tag.data[i*8+4:])
		if den == 0 {
			return 0, false
		}
		parts[i] = float64(num) / float64(den)
	}
	coords := parts[0] + parts[1]/60 + parts[2]/3600
	if parts[1] >= 60 || parts[2] >= 60 || coords > limit {
		return 0, false
	}
	if ref[0] == allowed[1] {
		coords = -coords
	}
	return coords, true
}
