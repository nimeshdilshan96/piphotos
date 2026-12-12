package thumbs

import (
	"bytes"
	"context"
	"image"
	"image/color"
	"image/jpeg"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/gen2brain/h265/heic"

	"piphotos/internal/library"
	"piphotos/internal/testutil"
)

// stored builds what a camera writes for orientation o given the upright
// image u, from the EXIF definitions of where row 0 and column 0 of the
// stored image sit in the upright one.
func stored(u *image.RGBA, o int) *image.RGBA {
	uw, uh := u.Bounds().Dx(), u.Bounds().Dy()
	sw, sh := uw, uh
	if o >= 5 {
		sw, sh = uh, uw
	}
	s := image.NewRGBA(image.Rect(0, 0, sw, sh))
	for r := 0; r < sh; r++ {
		for c := 0; c < sw; c++ {
			var x, y int // position in the upright image
			switch o {
			case 1: // row 0 top, col 0 left
				x, y = c, r
			case 2: // row 0 top, col 0 right
				x, y = uw-1-c, r
			case 3: // row 0 bottom, col 0 right
				x, y = uw-1-c, uh-1-r
			case 4: // row 0 bottom, col 0 left
				x, y = c, uh-1-r
			case 5: // row 0 left, col 0 top
				x, y = r, c
			case 6: // row 0 right, col 0 top
				x, y = uw-1-r, c
			case 7: // row 0 right, col 0 bottom
				x, y = uw-1-r, uh-1-c
			case 8: // row 0 left, col 0 bottom
				x, y = r, uh-1-c
			}
			s.SetRGBA(c, r, u.RGBAAt(x, y))
		}
	}
	return s
}

func TestOrientAllEight(t *testing.T) {
	// 3×2 with every pixel distinct.
	u := image.NewRGBA(image.Rect(0, 0, 3, 2))
	for i := 0; i < 6; i++ {
		u.SetRGBA(i%3, i/3, color.RGBA{uint8(i * 40), uint8(255 - i*40), uint8(i), 255})
	}
	for o := 1; o <= 8; o++ {
		got := Orient(stored(u, o), o)
		if got.Bounds() != u.Bounds() {
			t.Errorf("orientation %d: bounds %v, want %v", o, got.Bounds(), u.Bounds())
			continue
		}
		for y := 0; y < 2; y++ {
			for x := 0; x < 3; x++ {
				if got.RGBAAt(x, y) != u.RGBAAt(x, y) {
					t.Errorf("orientation %d: pixel (%d,%d) = %v, want %v", o, x, y, got.RGBAAt(x, y), u.RGBAAt(x, y))
				}
			}
		}
	}
}

type fixture struct {
	root string
	lib  *library.Library
	svc  *Service
}

func newFixture(t *testing.T) *fixture {
	t.Helper()
	root := t.TempDir()
	lib, err := library.New(root)
	if err != nil {
		t.Fatal(err)
	}
	lib.SetLogger(t.Logf)
	svc, err := New(t.TempDir(), 1, func(p *library.Photo) (string, error) { return lib.Resolve(p.Path) })
	if err != nil {
		t.Fatal(err)
	}
	svc.SetLogger(t.Logf)
	return &fixture{root, lib, svc}
}

func (f *fixture) add(t *testing.T, rel string, data []byte) *library.Photo {
	t.Helper()
	full := filepath.Join(f.root, filepath.FromSlash(rel))
	os.MkdirAll(filepath.Dir(full), 0o755)
	if err := os.WriteFile(full, data, 0o644); err != nil {
		t.Fatal(err)
	}
	p, err := f.lib.Add(rel)
	if err != nil {
		t.Fatal(err)
	}
	return p
}

func (f *fixture) addFile(t *testing.T, rel, src string) *library.Photo {
	t.Helper()
	b, err := os.ReadFile(src)
	if err != nil {
		t.Fatal(err)
	}
	return f.add(t, rel, b)
}

func (f *fixture) thumb(t *testing.T, p *library.Photo, size Size) image.Image {
	t.Helper()
	if err := f.svc.Generate(p, size); err != nil {
		t.Fatal(err)
	}
	path, ready, _ := f.svc.Lookup(p, size)
	if !ready {
		t.Fatal("thumbnail not ready after Generate")
	}
	r, err := os.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer r.Close()
	img, err := jpeg.Decode(r)
	if err != nil {
		t.Fatal(err)
	}
	return img
}

// assertUpright checks a thumbnail of testutil.Landscape: green strip on
// top, red on the left, blue on the right.
func assertUpright(t *testing.T, img image.Image, label string) {
	t.Helper()
	b := img.Bounds()
	w, h := b.Dx(), b.Dy()
	if w <= h {
		t.Errorf("%s: %dx%d, want landscape", label, w, h)
		return
	}
	if !testutil.Near(img, w/2, h/20, testutil.Green) ||
		!testutil.Near(img, w/4, h*3/4, testutil.Red) ||
		!testutil.Near(img, w*3/4, h*3/4, testutil.Blue) {
		t.Errorf("%s: not upright: top %v, left %v, right %v", label,
			img.At(w/2, h/20), img.At(w/4, h*3/4), img.At(w*3/4, h*3/4))
	}
}

func TestJPEGOrientationApplied(t *testing.T) {
	f := newFixture(t)
	u := testutil.Landscape(400, 200)
	for o := 1; o <= 8; o++ {
		data := testutil.JPEG(t, stored(u, o), o, "2020:01:02 03:04:05")
		p := f.add(t, "o"+string(rune('0'+o))+".jpg", data)
		if p.Width != 400 || p.Height != 200 {
			t.Errorf("orientation %d: indexed size %dx%d, want 400x200", o, p.Width, p.Height)
		}
		assertUpright(t, f.thumb(t, p, Small), "small, orientation "+string(rune('0'+o)))
	}
}

func TestLargeAlsoWritesSmallAndNeverUpscales(t *testing.T) {
	f := newFixture(t)
	p := f.add(t, "a.jpg", testutil.JPEG(t, testutil.Landscape(2000, 1000), 0, ""))
	large := f.thumb(t, p, Large)
	if b := large.Bounds(); b.Dx() != 1600 || b.Dy() != 800 {
		t.Errorf("large = %v, want 1600x800", b)
	}
	if !f.svc.Ready(p, Small) {
		t.Error("small not written alongside large")
	}
	small := f.thumb(t, p, Small)
	if b := small.Bounds(); b.Dx() != 800 || b.Dy() != 400 {
		t.Errorf("small = %v, want 800x400 (400 px short edge)", b)
	}

	tiny := f.add(t, "tiny.jpg", testutil.JPEG(t, testutil.Landscape(100, 50), 0, ""))
	if b := f.thumb(t, tiny, Large).Bounds(); b.Dx() != 100 || b.Dy() != 50 {
		t.Errorf("tiny large = %v, want 100x50 (no upscaling)", b)
	}
}

func TestHEICDecode(t *testing.T) {
	f := newFixture(t)
	p := f.addFile(t, "IMG_0001.HEIC", "../../testdata/sample.heic")
	if p.Format != library.HEIC {
		t.Fatalf("format = %q", p.Format)
	}
	assertUpright(t, f.thumb(t, p, Small), "heic small")
	assertUpright(t, f.thumb(t, p, Large), "heic large")
}

// TestHEICRotationAppliedOnce uses a file written by Apple's encoder from a
// JPEG with EXIF orientation 6. Like an iPhone HEIC, it stores the pixels
// unrotated with an irot box and also carries EXIF orientation 6. The
// thumbnail must be upright: applying EXIF as well would turn it 180°.
func TestHEICRotationAppliedOnce(t *testing.T) {
	data, err := os.ReadFile("../../testdata/rotated.heic")
	if err != nil {
		t.Fatal(err)
	}
	f := newFixture(t)
	x, err := heic.DecodeExif(bytes.NewReader(data))
	if err != nil || x.Orientation != 6 {
		t.Fatalf("fixture should carry EXIF orientation 6, got %+v, %v", x, err)
	}
	cfg, err := heic.DecodeConfig(bytes.NewReader(data))
	if err != nil || cfg.Width != 400 || cfg.Height != 200 {
		t.Fatalf("fixture should store 400x200 pixels, got %+v, %v", cfg, err)
	}

	p := f.add(t, "Trip/rotated.heic", data)
	if p.Width != 200 || p.Height != 400 {
		t.Errorf("indexed size = %dx%d, want display size 200x400", p.Width, p.Height)
	}
	for _, size := range []Size{Small, Large} {
		img := f.thumb(t, p, size)
		b := img.Bounds()
		w, h := b.Dx(), b.Dy()
		// The source is the landscape test image turned 90° clockwise for
		// display: red on top, blue at the bottom, green strip on the right.
		if w >= h ||
			!testutil.Near(img, w/3, h/4, testutil.Red) ||
			!testutil.Near(img, w/3, h*3/4, testutil.Blue) ||
			!testutil.Near(img, w-w/20-1, h/2, testutil.Green) {
			t.Errorf("%s: %dx%d not rotated exactly once: top %v, bottom %v, right %v", size, w, h,
				img.At(w/3, h/4), img.At(w/3, h*3/4), img.At(w-w/20-1, h/2))
		}
	}
}

func TestHEICWithWrongExtension(t *testing.T) {
	f := newFixture(t)
	p := f.addFile(t, "looks-like.jpg", "../../testdata/sample.heic")
	if p.Format != library.HEIC {
		t.Fatalf("format = %q, want heic", p.Format)
	}
	assertUpright(t, f.thumb(t, p, Small), "mislabelled heic")
}

func TestCacheInvalidatedOnChange(t *testing.T) {
	f := newFixture(t)
	path := filepath.Join(f.root, "a.jpg")
	p := f.add(t, "a.jpg", testutil.JPEG(t, testutil.Landscape(400, 200), 0, ""))
	f.thumb(t, p, Small)
	if !f.svc.Ready(p, Small) {
		t.Fatal("not ready after generation")
	}

	// Touch the original: same bytes, new mtime.
	later := p.ModTime.Add(2 * time.Second)
	if err := os.Chtimes(path, later, later); err != nil {
		t.Fatal(err)
	}
	p2, err := f.lib.Add("a.jpg")
	if err != nil {
		t.Fatal(err)
	}
	cachePath, ready, stale := f.svc.Lookup(p2, Small)
	if ready || !stale {
		t.Fatalf("after mtime change: ready=%v stale=%v, want stale", ready, stale)
	}
	if cachePath != f.svc.Path(p, Small) {
		t.Error("cache path should depend only on the relative path")
	}

	// A different size with the same mtime is also a change.
	os.WriteFile(path, testutil.JPEG(t, testutil.Landscape(500, 200), 0, ""), 0o644)
	os.Chtimes(path, later, later)
	p3, _ := f.lib.Add("a.jpg")
	if f.svc.Ready(p3, Small) {
		t.Fatal("size change not detected")
	}

	img := f.thumb(t, p3, Small)
	if b := img.Bounds(); b.Dx() != 500 || b.Dy() != 200 {
		t.Errorf("regenerated thumbnail = %v, want 500x200", b)
	}
	if f.svc.Ready(p, Small) {
		t.Error("old stamp still reported ready")
	}
}

func TestTruncatedCacheFileNotReady(t *testing.T) {
	f := newFixture(t)
	p := f.add(t, "a.jpg", testutil.JPEG(t, testutil.Landscape(400, 200), 0, ""))
	f.thumb(t, p, Small)
	path := f.svc.Path(p, Small)
	os.Truncate(path, 40)

	fresh, err := New(filepath.Dir(filepath.Dir(path)), 1, f.svc.resolve) // no memo
	if err != nil {
		t.Fatal(err)
	}
	if fresh.Ready(p, Small) {
		t.Error("truncated cache file reported ready")
	}
}

func TestUndecodableGetsPlaceholderThumbnail(t *testing.T) {
	f := newFixture(t)
	// Valid JPEG header, garbage body.
	data := testutil.JPEG(t, testutil.Landscape(400, 200), 0, "")
	for i := len(data) / 2; i < len(data)-2; i++ {
		data[i] = 0
	}
	p := f.add(t, "broken.jpg", data)
	if err := f.svc.Generate(p, Small); err == nil {
		t.Log("decoder tolerated the damage; nothing to check")
		return
	}
	if !f.svc.Ready(p, Small) {
		t.Error("undecodable file left without a thumbnail; clients would poll forever")
	}
}

func TestWorkerPool(t *testing.T) {
	f := newFixture(t)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	f.svc.Start(ctx)
	var photos []*library.Photo
	for i := 0; i < 5; i++ {
		photos = append(photos, f.add(t, "p"+string(rune('a'+i))+".jpg", testutil.JPEG(t, testutil.Landscape(200, 100), 0, "")))
	}
	f.svc.Pregen(photos)
	f.svc.Request(photos[0], Large)
	f.svc.Request(photos[0], Large) // deduplicated

	deadline := time.Now().Add(10 * time.Second)
	for f.svc.Pending() > 0 && time.Now().Before(deadline) {
		time.Sleep(10 * time.Millisecond)
	}
	for _, p := range photos {
		if !f.svc.Ready(p, Small) {
			t.Errorf("%s: small not generated", p.Path)
		}
	}
	if !f.svc.Ready(photos[0], Large) {
		t.Error("requested large not generated")
	}
}

// with-thumb.heic (from the h265 module's test data) is 320×240 with a
// 64×48 embedded thumbnail.
func TestHEICEmbeddedThumbnail(t *testing.T) {
	f := newFixture(t)
	p := f.addFile(t, "t.heic", "../../testdata/with-thumb.heic")

	// Too small to use: Small comes from a full decode.
	if b := f.thumb(t, p, Small).Bounds(); b.Dx() != 320 || b.Dy() != 240 {
		t.Errorf("small from full decode = %v, want 320x240", b)
	}

	// With the threshold lowered, the embedded thumbnail is used directly.
	old := minEmbeddedShort
	minEmbeddedShort = 48
	t.Cleanup(func() { minEmbeddedShort = old })
	if b := f.thumb(t, p, Small).Bounds(); b.Dx() != 64 || b.Dy() != 48 {
		t.Errorf("small from embedded thumbnail = %v, want 64x48", b)
	}
	// Large always decodes the full image.
	if b := f.thumb(t, p, Large).Bounds(); b.Dx() != 320 || b.Dy() != 240 {
		t.Errorf("large = %v, want 320x240", b)
	}
}

func TestFit(t *testing.T) {
	cases := []struct {
		size         Size
		w, h, ww, wh int
	}{
		{Small, 4032, 3024, 533, 400},   // 4:3 landscape: short edge 400
		{Small, 3024, 4032, 400, 533},   // portrait
		{Small, 4000, 4000, 400, 400},   // square
		{Small, 12000, 2000, 1200, 200}, // panorama: long edge capped
		{Small, 300, 200, 300, 200},     // never upscaled
		{Large, 4032, 3024, 1600, 1200},
		{Large, 3024, 4032, 1200, 1600},
		{Large, 1000, 800, 1000, 800},
	}
	for _, c := range cases {
		if w, h := c.size.Fit(c.w, c.h); w != c.ww || h != c.wh {
			t.Errorf("%s.Fit(%d, %d) = %dx%d, want %dx%d", c.size, c.w, c.h, w, h, c.ww, c.wh)
		}
	}
}

// Catmull-Rom on the last step keeps edges crisper than area averaging
// alone: a hard black/white edge should stay steep.
func TestScaleIsSharp(t *testing.T) {
	src := image.NewRGBA(image.Rect(0, 0, 2400, 1800))
	for y := 0; y < 1800; y++ {
		for x := 0; x < 2400; x++ {
			v := uint8(0)
			if x >= 1200 {
				v = 255
			}
			src.SetRGBA(x, y, color.RGBA{v, v, v, 255})
		}
	}
	out := Scale(src, Small)
	if b := out.Bounds(); b.Dx() != 533 || b.Dy() != 400 {
		t.Fatalf("size = %v", b)
	}
	// Columns two pixels either side of the edge must be near pure.
	mid := 533 / 2
	if l, r := out.RGBAAt(mid-2, 200).R, out.RGBAAt(mid+3, 200).R; l > 20 || r < 235 {
		t.Errorf("edge blurred: left %d, right %d", l, r)
	}
}
