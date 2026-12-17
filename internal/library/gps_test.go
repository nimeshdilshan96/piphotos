package library

import (
	"bytes"
	"encoding/binary"
	"testing"
)

// Synthetic TIFF with inline hemisphere references and two rational triples.
// Never use a user's location history as a test fixture.
func gpsFixture(order binary.ByteOrder) []byte {
	b := make([]byte, 128)
	copy(b, "II")
	if order == binary.BigEndian {
		copy(b, "MM")
	}
	put16 := func(i int, v uint16) { order.PutUint16(b[i:], v) }
	put32 := func(i int, v uint32) { order.PutUint32(b[i:], v) }
	put16(2, 42)
	put32(4, 8)
	put16(8, 1)
	// The first directory points to a GPS subdirectory at byte 26.
	put16(10, 0x8825)
	put16(12, 4)
	put32(14, 1)
	put32(18, 26)
	put16(26, 4)
	for i, ref := range []byte{'S', 'W'} {
		pos := 28 + 24*i
		put16(pos, uint16(1+2*i))
		put16(pos+2, 2)
		put32(pos+4, 2)
		b[pos+8] = ref
		put16(pos+12, uint16(2+2*i))
		put16(pos+14, 5)
		put32(pos+16, 3)
		put32(pos+20, uint32(80+24*i))
	}
	for i, value := range []uint32{12, 30, 0, 45, 15, 0} {
		put32(80+i*8, value)
		put32(84+i*8, 1)
	}
	return b
}

func TestGPSCoordinates(t *testing.T) {
	for _, order := range []binary.ByteOrder{binary.LittleEndian, binary.BigEndian} {
		raw := gpsFixture(order)
		var m meta
		m.applyExif(raw, nil)
		if m.details.GPSState != "valid" || m.details.Latitude != -12.5 || m.details.Longitude != -45.25 {
			t.Fatalf("%v: %+v", order, m.details)
		}
		raw[36], raw[60] = 'N', 'E'
		order.PutUint32(raw[80:], 0)
		order.PutUint32(raw[88:], 0)
		m.applyExif(raw, nil)
		if m.details.GPSState != "valid" || m.details.Latitude != 0 || m.details.Longitude != 45.25 {
			t.Fatalf("equator %v: %+v", order, m.details)
		}
		order.PutUint32(raw[104:], 0)
		order.PutUint32(raw[112:], 0)
		m.applyExif(raw, nil)
		if m.details.GPSState == "valid" {
			t.Fatal("unconfirmed zero pair should remain unknown")
		}
	}
}

func TestGPSInvalidData(t *testing.T) {
	for _, tc := range []struct {
		name   string
		offset int
		value  uint32
	}{
		{"bad latitude", 80, 91}, {"bad longitude", 104, 181}, {"invalid minutes", 88, 60},
		{"invalid seconds", 120, 60}, {"zero denominator", 84, 0}, {"missing reference", 36, 0},
		{"bad directory", 18, 0xffffffff}, {"truncated coordinate", 48, 120},
	} {
		t.Run(tc.name, func(t *testing.T) {
			raw := gpsFixture(binary.LittleEndian)
			binary.LittleEndian.PutUint32(raw[tc.offset:], tc.value)
			var m meta
			m.applyExif(raw, nil)
			if m.details.GPSState != "invalid" && m.details.GPSState != "unreadable" {
				t.Errorf("unexpected GPS state %q", m.details.GPSState)
			}
		})
	}
}

func TestJPEGMetadataAfterXMP(t *testing.T) {
	var data bytes.Buffer
	data.Write([]byte{0xff, 0xd8})
	for _, body := range [][]byte{[]byte("http://ns.adobe.com/xap/1.0/\x00"), append([]byte("Exif\x00\x00"), gpsFixture(binary.BigEndian)...)} {
		data.Write([]byte{0xff, 0xe1, 0, byte(len(body) + 2)})
		data.Write(body)
	}
	data.Write([]byte{0xff, 0xd9})
	var m meta
	m.applyExif(jpegExif(&data))
	if m.details.GPSState != "valid" {
		t.Errorf("GPS state %q", m.details.GPSState)
	}
}

func FuzzLocationMetadata(f *testing.F) {
	f.Add(gpsFixture(binary.LittleEndian))
	f.Add(gpsFixture(binary.BigEndian))
	f.Fuzz(func(t *testing.T, data []byte) {
		var m meta
		m.applyExif(data, nil)
		if m.details.GPSState == "valid" {
			lat, lon := m.details.Latitude, m.details.Longitude
			if !(lat >= -90 && lat <= 90 && lon >= -180 && lon <= 180 && (lat != 0 || lon != 0)) {
				t.Fatal("invalid position marked valid")
			}
		}
	})
}
