package thumbs

import (
	"bufio"
	"bytes"
	"encoding/binary"
	"image"
	"image/jpeg"
	"math/rand"
	"os"
	"path/filepath"
	"testing"

	"piphotos/internal/library"
	"piphotos/internal/testutil"
)

// The p3.* fixtures were written by Apple's ImageIO with the Display P3
// profile, as an iPhone does.
func TestReadICCFromFixtures(t *testing.T) {
	var ref []byte
	for _, c := range []struct {
		file   string
		format library.Format
	}{
		{"p3.jpg", library.JPEG},
		{"p3.heic", library.HEIC},
		{"p3.png", library.PNG},
	} {
		icc := readICC(filepath.Join("../../testdata", c.file), c.format)
		if icc == nil {
			t.Errorf("%s: no profile found", c.file)
			continue
		}
		if !bytes.Contains(icc, []byte("desc")) || string(icc[36:40]) != "acsp" {
			t.Errorf("%s: not an ICC profile", c.file)
		}
		if ref == nil {
			ref = icc
		} else if !bytes.Equal(ref, icc) {
			t.Logf("%s: profile differs from p3.jpg's (%d vs %d bytes)", c.file, len(icc), len(ref))
		}
	}
	// Files without a profile.
	if icc := readICC("../../testdata/sample.heic", library.HEIC); icc != nil {
		// ImageIO may write an sRGB profile; that is fine, just not P3.
		t.Logf("sample.heic carries a %d-byte profile", len(icc))
	}
	plain := filepath.Join(t.TempDir(), "plain.jpg")
	os.WriteFile(plain, testutil.JPEG(t, testutil.Landscape(16, 16), 6, "2020:01:01 00:00:00"), 0o644)
	if icc := readICC(plain, library.JPEG); icc != nil {
		t.Error("profile found in a JPEG that has none")
	}
}

func TestThumbnailsCarryProfile(t *testing.T) {
	for _, name := range []string{"p3.jpg", "p3.heic", "p3.png"} {
		f := newFixture(t)
		src := filepath.Join("../../testdata", name)
		p := f.addFile(t, "Album/"+name, src)
		want := srgbICC
		for _, size := range []Size{Small, Large} {
			if err := f.svc.Generate(p, size); err != nil {
				t.Fatal(err)
			}
			path := f.svc.Path(p, size)
			got := readICC(path, library.JPEG)
			if !bytes.Equal(got, want) {
				t.Errorf("%s %s: thumbnail profile %d bytes, want %d", name, size, len(got), len(want))
			}
			if !f.svc.Ready(p, size) {
				t.Errorf("%s %s: stamp unreadable after adding the profile", name, size)
			}
			b, _ := os.ReadFile(path)
			if _, err := jpeg.Decode(bytes.NewReader(b)); err != nil {
				t.Errorf("%s %s: thumbnail no longer decodes: %v", name, size, err)
			}
		}
	}
}

func TestUntaggedSourceUsesSRGB(t *testing.T) {
	f := newFixture(t)
	p := f.add(t, "a.jpg", testutil.JPEG(t, testutil.Landscape(400, 300), 0, ""))
	if err := f.svc.Generate(p, Small); err != nil {
		t.Fatal(err)
	}
	b, _ := os.ReadFile(f.svc.Path(p, Small))
	if !bytes.Equal(jpegICC(bufio.NewReader(bytes.NewReader(b))), srgbICC) {
		t.Error("missing sRGB output profile")
	}
}

func fakeICC(n int) []byte {
	b := make([]byte, n)
	rand.New(rand.NewSource(1)).Read(b)
	copy(b[36:], "acsp")
	return b
}

func TestICCSplitAcrossSegments(t *testing.T) {
	icc := fakeICC(150_000) // needs three APP2 segments
	jpg := testutil.JPEG(t, testutil.Landscape(64, 32), 0, "")
	out := withICC(withComment(jpg, stampPrefix+"x"), icc)
	if got := jpegICC(bufio.NewReader(bytes.NewReader(out))); !bytes.Equal(got, icc) {
		t.Fatalf("round trip lost the profile: %d bytes", len(got))
	}
	if _, err := jpeg.Decode(bytes.NewReader(out)); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(t.TempDir(), "t.jpg")
	os.WriteFile(path, out, 0o644)
	if s, err := readStamp(path); err != nil || s != "x" {
		t.Errorf("stamp = %q, %v", s, err)
	}
}

func TestWebPICC(t *testing.T) {
	icc := fakeICC(301) // odd length: chunk is padded
	var b bytes.Buffer
	chunk := func(typ string, data []byte) {
		b.WriteString(typ)
		binary.Write(&b, binary.LittleEndian, uint32(len(data)))
		b.Write(data)
		if len(data)%2 == 1 {
			b.WriteByte(0)
		}
	}
	b.WriteString("RIFF\x00\x00\x00\x00WEBP")
	chunk("VP8X", make([]byte, 10))
	chunk("ICCP", icc)
	chunk("VP8 ", []byte{1, 2, 3, 4})
	if got := webpICC(bufio.NewReader(&b)); !bytes.Equal(got, icc) {
		t.Errorf("webp profile = %d bytes", len(got))
	}
}

func TestMalformedInputsDoNotPanic(t *testing.T) {
	inputs := [][]byte{
		nil, {0xFF}, {0xFF, 0xD8, 0xFF, 0xE2, 0x00}, {0xFF, 0xD8, 0xFF, 0xE2, 0x00, 0x01},
		[]byte("\x89PNG\r\n\x1a\n\x00\x00\x00\x05iCCP\x00"),
		[]byte("\x00\x00\x00\x08meta"), []byte("\x00\x00\x00\x01meta\x00\x00"),
		[]byte("\x00\x00\x00\x10meta\x00\x00\x00\x00\x00\x00\x00\xffiprp"),
	}
	for _, in := range inputs {
		jpegICC(bufio.NewReader(bytes.NewReader(in)))
		pngICC(bufio.NewReader(bytes.NewReader(in)))
		webpICC(bufio.NewReader(bytes.NewReader(in)))
		heicICC(bufio.NewReader(bytes.NewReader(in)))
	}
}

// Display P3 uses the same transfer function as sRGB. Replace only the
// three D50-adapted colourants so the test needs no external photo.
func TestPreviewSRGBPixels(t *testing.T) {
	profile := bytes.Clone(srgbICC)
	for tag, xyz := range map[string][3]float64{
		"rXYZ": {.5151, .2412, -.00105},
		"gXYZ": {.29198, .69225, .04188},
		"bXYZ": {.1571, .06657, .78407},
	} {
		data := iccTag(profile, tag)
		for i, v := range xyz {
			binary.BigEndian.PutUint32(data[8+i*4:], uint32(int32(v*65536)))
		}
	}
	img := image.NewRGBA(image.Rect(0, 0, 32, 32))
	for i := 0; i < len(img.Pix); i += 4 {
		copy(img.Pix[i:], []byte{180, 90, 60, 255})
	}
	var buf bytes.Buffer
	if err := jpeg.Encode(&buf, img, &jpeg.Options{Quality: 100}); err != nil {
		t.Fatal(err)
	}
	original := withICC(buf.Bytes(), profile)
	f := newFixture(t)
	p := f.add(t, "source.jpg", original)
	for _, size := range []Size{Large, Small} {
		preview := f.thumb(t, p, size)
		r, g, b, _ := preview.At(16, 16).RGBA()
		// LittleCMS reference for Display P3 (180,90,60), allowing JPEG rounding.
		for i, v := range []int{int(r >> 8), int(g >> 8), int(b >> 8)} {
			want := [3]int{193, 83, 51}[i]
			if v < want-4 || v > want+4 {
				t.Errorf("%v channel %d: got %d want %d", size, i, v, want)
			}
		}
		if !bytes.Equal(readICC(f.svc.Path(p, size), library.JPEG), srgbICC) {
			t.Error("wrong preview profile")
		}
	}
	after, err := os.ReadFile(filepath.Join(f.root, "source.jpg"))
	if err != nil || !bytes.Equal(after, original) {
		t.Fatal("original changed or unreadable", err)
	}
}
