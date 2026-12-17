package processing

import (
	"os"
	"path/filepath"
	"piphotos/internal/library"
	"piphotos/internal/testutil"
	"testing"
	"time"
)

func TestExpireMissingOnly(t *testing.T) {
	s, root := testIndex(t)
	p := makePhoto(t, s, root, "missing.jpg", testutil.JPEG(t, testutil.Landscape(32, 16), 0, ""))
	now := time.Now()
	runSnapshot(t, s, []*library.Photo{p}, now, true)
	runSnapshot(t, s, []*library.Photo{p}, now.Add(time.Minute), true)
	runSnapshot(t, s, nil, now.Add(time.Hour), true)
	n := 0
	s.preview.Expire = func(got *library.Photo) error {
		if got.Format != p.Format || got.Path != p.Path || got.Stamp() != p.Stamp() {
			t.Fatal("wrong version")
		}
		n++
		return nil
	}
	check := func(days, want int) {
		t.Helper()
		if err := s.expirePreviews(t.Context(), now.AddDate(0, 0, days)); err != nil || n != want {
			t.Fatalf("days=%d removed=%d err=%v", days, n, err)
		}
	}
	check(32, 0)
	if err := os.Remove(filepath.Join(root, p.Path)); err != nil {
		t.Fatal(err)
	}
	check(1, 0)
	check(32, 1)
}
