package library

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"piphotos/internal/testutil"
)

func TestIDRoundTrip(t *testing.T) {
	for _, rel := range []string{
		"a.jpg",
		"Trip/IMG_0001.HEIC",
		"Uploads/2026/11/photo with spaces.jpg",
		"Ålbum/ünïcödé 写真.png",
		"a/b/c/d.webp",
	} {
		id := EncodeID(rel)
		got, err := DecodeID(id)
		if err != nil || got != rel {
			t.Errorf("DecodeID(EncodeID(%q)) = %q, %v", rel, got, err)
		}
		for _, c := range id {
			if !(c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9' || c == '-' || c == '_') {
				t.Errorf("id %q for %q is not URL-safe", id, rel)
			}
		}
	}
}

func TestDecodeIDRejectsTraversal(t *testing.T) {
	for _, rel := range []string{
		"../etc/passwd",
		"..",
		"/etc/passwd",
		"a/../../etc/passwd",
		"a/../b.jpg", // not clean
		"./a.jpg",
		"a//b.jpg",
		"a\\..\\b.jpg",
		"a.jpg\x00.png",
		".",
		"",
	} {
		if _, err := DecodeID(EncodeID(rel)); !errors.Is(err, ErrBadPath) {
			t.Errorf("DecodeID(EncodeID(%q)) err = %v, want ErrBadPath", rel, err)
		}
	}
	for _, id := range []string{"", "!!!", "a b", "Li4vZXRjL3Bhc3N3ZA=="} {
		if _, err := DecodeID(id); err == nil {
			t.Errorf("DecodeID(%q) accepted", id)
		}
	}
}

func TestSniff(t *testing.T) {
	heicFile, err := os.ReadFile("../../testdata/sample.heic")
	if err != nil {
		t.Fatal(err)
	}
	jpg := testutil.JPEG(t, testutil.Landscape(8, 8), 0, "")
	cases := []struct {
		name string
		head []byte
		want Format
		ok   bool
	}{
		{"heic", heicFile, HEIC, true},
		{"jpeg", jpg, JPEG, true},
		{"png", []byte("\x89PNG\r\n\x1a\n\x00\x00\x00\x0dIHDR"), PNG, true},
		{"gif", []byte("GIF89a\x01\x00\x01\x00"), GIF, true},
		{"webp", []byte("RIFF\x00\x00\x00\x00WEBPVP8 "), WebP, true},
		{"avif", []byte("\x00\x00\x00\x1cftypavif\x00\x00\x00\x00avifmif1miaf"), "", false},
		{"mif1 only", []byte("\x00\x00\x00\x18ftypmif1\x00\x00\x00\x00mif1heic"), HEIC, true},
		{"mov", []byte("\x00\x00\x00\x14ftypqt  \x00\x00\x00\x00qt  "), "", false},
		{"text", []byte("hello world"), "", false},
		{"empty", nil, "", false},
	}
	for _, c := range cases {
		got, ok := Sniff(c.head)
		if got != c.want || ok != c.ok {
			t.Errorf("%s: Sniff = %q, %v; want %q, %v", c.name, got, ok, c.want, c.ok)
		}
	}
}

func write(t *testing.T, path string, data []byte) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, data, 0o644); err != nil {
		t.Fatal(err)
	}
}

func copyFile(t *testing.T, src, dst string) {
	t.Helper()
	b, err := os.ReadFile(src)
	if err != nil {
		t.Fatal(err)
	}
	write(t, dst, b)
}

func newLib(t *testing.T, root string, exclude ...string) *Library {
	t.Helper()
	l, err := New(root, exclude...)
	if err != nil {
		t.Fatal(err)
	}
	l.SetLogger(t.Logf)
	return l
}

func TestScan(t *testing.T) {
	root := t.TempDir()
	jpg := testutil.JPEG(t, testutil.Landscape(40, 20), 6, "2021:06:15 10:30:00")
	write(t, filepath.Join(root, "loose.jpg"), testutil.JPEG(t, testutil.Landscape(40, 20), 0, ""))
	write(t, filepath.Join(root, "Trip", "rotated.jpg"), jpg)
	write(t, filepath.Join(root, "Trip", "day2", "nested.JPG"), jpg)
	copyFile(t, "../../testdata/rotated.heic", filepath.Join(root, "Trip", "IMG_0001.HEIC"))
	// A HEIC saved with the wrong extension, as some apps do.
	copyFile(t, "../../testdata/sample.heic", filepath.Join(root, "Trip", "mislabelled.jpg"))
	// Live Photo companion, non-images and hidden files are ignored.
	write(t, filepath.Join(root, "Trip", "IMG_0001.MOV"), []byte("\x00\x00\x00\x14ftypqt  "))
	write(t, filepath.Join(root, "Trip", "notes.txt"), []byte("hi"))
	write(t, filepath.Join(root, "Trip", "fake.png"), []byte("not really a png"))
	write(t, filepath.Join(root, "Trip", "._rotated.jpg"), jpg)
	write(t, filepath.Join(root, ".thumbs", "x.jpg"), jpg)
	// The cache folder may live inside the photos folder; it must be skipped.
	cache := filepath.Join(root, "cache")
	write(t, filepath.Join(cache, "small", "x.jpg"), jpg)

	l := newLib(t, root, cache)
	if err := l.Scan(); err != nil {
		t.Fatal(err)
	}

	if got := len(l.All()); got != 5 {
		for _, p := range l.All() {
			t.Log(p.Path)
		}
		t.Fatalf("indexed %d photos, want 5", got)
	}
	albums := l.Albums()
	if len(albums) != 2 || albums[0].Name != "Trip" || albums[0].Count != 4 || albums[1].Name != UnsortedAlbum || albums[1].Count != 1 {
		t.Fatalf("albums = %+v", albums)
	}

	get := func(rel string) *Photo {
		t.Helper()
		p, err := l.Get(EncodeID(rel))
		if err != nil {
			t.Fatalf("Get(%s): %v", rel, err)
		}
		return p
	}

	rot := get("Trip/rotated.jpg")
	if rot.Width != 20 || rot.Height != 40 {
		t.Errorf("rotated JPEG size = %dx%d, want display size 20x40", rot.Width, rot.Height)
	}
	if want := time.Date(2021, 6, 15, 10, 30, 0, 0, time.Local); !rot.Taken.Equal(want) {
		t.Errorf("taken = %v, want %v", rot.Taken, want)
	}

	mis := get("Trip/mislabelled.jpg")
	if mis.Format != HEIC {
		t.Errorf("mislabelled.jpg format = %q, want heic", mis.Format)
	}

	h := get("Trip/IMG_0001.HEIC")
	if h.Format != HEIC || h.Width != 200 || h.Height != 400 {
		t.Errorf("HEIC = %s %dx%d, want heic 200x400", h.Format, h.Width, h.Height)
	}
	if want := time.Date(2021, 6, 15, 10, 30, 0, 0, time.Local); !h.Taken.Equal(want) {
		t.Errorf("HEIC taken = %v, want %v (from EXIF)", h.Taken, want)
	}

	loose := get("loose.jpg")
	if loose.Album != UnsortedAlbum {
		t.Errorf("loose.jpg album = %q", loose.Album)
	}
	if fi, _ := os.Stat(filepath.Join(root, "loose.jpg")); !loose.Taken.Equal(fi.ModTime()) {
		t.Errorf("loose.jpg taken = %v, want mtime fallback", loose.Taken)
	}

	// Newest first: the EXIF-dated 2021 photos sort after files dated now.
	list, _ := l.Photos("Trip")
	if list[0].Taken.Before(list[len(list)-1].Taken) {
		t.Errorf("album not sorted newest first")
	}
}

func TestRescanPicksUpChanges(t *testing.T) {
	root := t.TempDir()
	write(t, filepath.Join(root, "a.jpg"), testutil.JPEG(t, testutil.Landscape(8, 8), 0, ""))
	l := newLib(t, root)
	if err := l.Scan(); err != nil {
		t.Fatal(err)
	}
	first, _ := l.Get(EncodeID("a.jpg"))

	// Unchanged files keep the same Photo (not re-read).
	if err := l.Scan(); err != nil {
		t.Fatal(err)
	}
	again, _ := l.Get(EncodeID("a.jpg"))
	if again != first {
		t.Error("unchanged file was re-indexed")
	}

	// New file copied in, old one changed, another deleted.
	write(t, filepath.Join(root, "b.jpg"), testutil.JPEG(t, testutil.Landscape(8, 8), 0, ""))
	write(t, filepath.Join(root, "a.jpg"), testutil.JPEG(t, testutil.Landscape(16, 8), 0, ""))
	future := time.Now().Add(time.Hour)
	os.Chtimes(filepath.Join(root, "a.jpg"), future, future)
	if err := l.Scan(); err != nil {
		t.Fatal(err)
	}
	if len(l.All()) != 2 {
		t.Fatalf("got %d photos after adding one", len(l.All()))
	}
	changed, _ := l.Get(EncodeID("a.jpg"))
	if changed.Width != 16 || changed.Stamp() == first.Stamp() {
		t.Errorf("changed file not re-read: %+v", changed)
	}

	os.Remove(filepath.Join(root, "b.jpg"))
	l.Scan()
	if _, err := l.Get(EncodeID("b.jpg")); !errors.Is(err, ErrNotFound) {
		t.Errorf("deleted file still indexed: %v", err)
	}
}

func TestSymlinkOutsideRootRejected(t *testing.T) {
	root := t.TempDir()
	outside := t.TempDir()
	secret := filepath.Join(outside, "secret.jpg")
	write(t, secret, testutil.JPEG(t, testutil.Landscape(8, 8), 0, ""))
	inside := filepath.Join(root, "Album", "ok.jpg")
	write(t, inside, testutil.JPEG(t, testutil.Landscape(8, 8), 0, ""))

	if err := os.Symlink(secret, filepath.Join(root, "Album", "escape.jpg")); err != nil {
		t.Skip("symlinks unsupported:", err)
	}
	if err := os.Symlink(outside, filepath.Join(root, "Linked")); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(inside, filepath.Join(root, "Album", "alias.jpg")); err != nil {
		t.Fatal(err)
	}

	l := newLib(t, root)
	if err := l.Scan(); err != nil {
		t.Fatal(err)
	}
	if _, err := l.Get(EncodeID("Album/escape.jpg")); err == nil {
		t.Error("symlink to a file outside the photos folder was indexed")
	}
	if _, err := l.Get(EncodeID("Linked/secret.jpg")); err == nil {
		t.Error("file under a symlinked folder outside the photos folder was indexed")
	}
	if _, err := l.Get(EncodeID("Album/alias.jpg")); err != nil {
		t.Errorf("symlink within the photos folder rejected: %v", err)
	}
	if _, err := l.Resolve("Album/escape.jpg"); !errors.Is(err, ErrBadPath) {
		t.Errorf("Resolve(escape) err = %v, want ErrBadPath", err)
	}
	if _, err := l.Resolve("../" + filepath.Base(outside) + "/secret.jpg"); !errors.Is(err, ErrBadPath) {
		t.Errorf("Resolve(../) err = %v, want ErrBadPath", err)
	}
}

// TestConcurrentAccess is meaningful under -race.
func TestConcurrentAccess(t *testing.T) {
	root := t.TempDir()
	for i := 0; i < 20; i++ {
		write(t, filepath.Join(root, "A", string(rune('a'+i))+".jpg"), testutil.JPEG(t, testutil.Landscape(8, 8), 0, ""))
	}
	l := newLib(t, root)
	l.Scan()

	var wg sync.WaitGroup
	for i := 0; i < 4; i++ {
		wg.Add(3)
		go func() { defer wg.Done(); l.Scan() }()
		go func(i int) {
			defer wg.Done()
			rel := "A/new" + string(rune('a'+i)) + ".jpg"
			write(t, filepath.Join(root, rel), testutil.JPEG(t, testutil.Landscape(8, 8), 0, ""))
			if _, err := l.Add(rel); err != nil {
				t.Error(err)
			}
		}(i)
		go func() {
			defer wg.Done()
			for _, p := range l.All() {
				l.Get(p.ID)
			}
			l.Albums()
			l.Photos("A")
		}()
	}
	wg.Wait()
	if n := len(l.All()); n != 24 {
		t.Errorf("got %d photos, want 24", n)
	}
}

func TestRunSkipsTickerWhenIdleAndStillTriggers(t *testing.T) {
	root := t.TempDir()
	write(t, filepath.Join(root, "A", "one.jpg"), testutil.JPEG(t, testutil.Landscape(8, 8), 0, ""))
	l := newLib(t, root)

	var allowed atomic.Bool
	var scans atomic.Int32
	l.SetRescanAllowed(allowed.Load)
	l.OnScan(func([]*Photo) { scans.Add(1) })

	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		defer close(done)
		l.Run(ctx, 15*time.Millisecond)
	}()

	// While idle (allowed=false), ticker intervals must not trigger scans.
	time.Sleep(60 * time.Millisecond)
	if got := scans.Load(); got != 0 {
		t.Fatalf("expected 0 ticker scans while idle, got %d", got)
	}

	// Explicit Trigger must always scan even when allowed=false.
	l.Trigger()
	deadline := time.Now().Add(500 * time.Millisecond)
	for scans.Load() < 1 && time.Now().Before(deadline) {
		time.Sleep(5 * time.Millisecond)
	}
	if got := scans.Load(); got != 1 {
		t.Fatalf("expected Trigger to run 1 scan while idle, got %d", got)
	}

	// Once active (allowed=true), periodic ticker scans resume.
	allowed.Store(true)
	deadline = time.Now().Add(500 * time.Millisecond)
	for scans.Load() < 2 && time.Now().Before(deadline) {
		time.Sleep(5 * time.Millisecond)
	}
	if got := scans.Load(); got < 2 {
		t.Fatalf("expected ticker scans to resume when allowed=true, got %d", got)
	}

	cancel()
	<-done
}
