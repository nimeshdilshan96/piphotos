package storage

import (
	"bytes"
	"errors"
	"os"
	"path/filepath"
	"testing"
)

func writeFile(t *testing.T, path string, size int) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, bytes.Repeat([]byte("a"), size), 0o644); err != nil {
		t.Fatal(err)
	}
}

func TestTreeAggregationAndCache(t *testing.T) {
	root := t.TempDir()
	photos := filepath.Join(root, "photos")
	writeFile(t, filepath.Join(photos, "root.jpg"), 100)
	writeFile(t, filepath.Join(photos, "trip", "a.jpg"), 300)
	writeFile(t, filepath.Join(photos, "trip", "b.jpg"), 200)
	writeFile(t, filepath.Join(photos, ".trash", "gone.jpg"), 50)
	writeFile(t, filepath.Join(root, "cache", "thumb.jpg"), 400)

	outside := t.TempDir()
	writeFile(t, filepath.Join(outside, "secret.txt"), 999)
	_ = os.Symlink(outside, filepath.Join(root, "escape"))

	sc, err := New(root, photos)
	if err != nil {
		t.Fatal(err)
	}
	tr, err := sc.Tree(false)
	if err != nil {
		t.Fatal(err)
	}
	if tr.Disk.TotalBytes == 0 {
		t.Fatal("expected Disk.TotalBytes > 0")
	}
	if tr.Root.Size != 1050 {
		t.Fatalf("root size = %d, want 1050", tr.Root.Size)
	}
	if tr.Root.Files != 5 {
		t.Fatalf("root files = %d, want 5", tr.Root.Files)
	}
	if len(tr.Root.Children) != 2 {
		t.Fatalf("root children = %d, want 2 (symlink skipped)", len(tr.Root.Children))
	}
	if tr.Root.Children[0].Name != "photos" || tr.Root.Children[0].AlbumKey != "_all" {
		t.Fatalf("first child = %+v, want photos (_all)", tr.Root.Children[0])
	}
	if tr.Root.Children[0].DirectSize != 100 || tr.Root.Children[0].DirectFiles != 1 {
		t.Fatalf("photos direct = %d/%d, want 100/1", tr.Root.Children[0].DirectSize, tr.Root.Children[0].DirectFiles)
	}
	var tripNode *DirNode
	for _, c := range tr.Root.Children[0].Children {
		if c.Name == "trip" {
			tripNode = c
		}
		if c.Name == ".trash" && c.AlbumKey != "" {
			t.Fatalf(".trash should not have albumKey, got %q", c.AlbumKey)
		}
	}
	if tripNode == nil || tripNode.AlbumKey != "trip" || tripNode.Size != 500 || tripNode.Files != 2 {
		t.Fatalf("unexpected tripNode: %+v", tripNode)
	}

	// Cache check
	tr2, err := sc.Tree(false)
	if err != nil {
		t.Fatal(err)
	}
	if !tr2.ScannedAt.Equal(tr.ScannedAt) {
		t.Fatalf("expected cached tree, got %v vs %v", tr2.ScannedAt, tr.ScannedAt)
	}
	tr3, err := sc.Tree(true)
	if err != nil {
		t.Fatal(err)
	}
	if !tr3.ScannedAt.After(tr.ScannedAt) && tr3.ScannedAt.Equal(tr.ScannedAt) {
		// Force refresh should at least return a non-earlier timestamp
		if tr3 == tr {
			t.Fatal("expected force=true to return a newly scanned tree")
		}
	}
}

func TestListDirSortingTruncationAndLookup(t *testing.T) {
	root := t.TempDir()
	photos := filepath.Join(root, "photos")
	writeFile(t, filepath.Join(photos, "trip", "small.jpg"), 10)
	writeFile(t, filepath.Join(photos, "trip", "large.jpg"), 500)
	writeFile(t, filepath.Join(photos, "trip", "mid.jpg"), 100)
	if err := os.MkdirAll(filepath.Join(photos, "trip", "sub"), 0o755); err != nil {
		t.Fatal(err)
	}

	sc, err := New(root, photos)
	if err != nil {
		t.Fatal(err)
	}
	listing, err := sc.ListDir("photos/trip", 2, func(rel string) (string, bool) {
		if rel == "trip/large.jpg" {
			return "id-large", true
		}
		return "", false
	})
	if err != nil {
		t.Fatal(err)
	}
	if listing.AlbumKey != "trip" {
		t.Fatalf("albumKey = %q, want trip", listing.AlbumKey)
	}
	if listing.TotalFiles != 3 || !listing.Truncated {
		t.Fatalf("totalFiles=%d truncated=%v, want 3/true", listing.TotalFiles, listing.Truncated)
	}
	if len(listing.Entries) != 3 {
		t.Fatalf("entries=%d, want 3 (1 dir + 2 files)", len(listing.Entries))
	}
	if !listing.Entries[0].IsDir || listing.Entries[0].Name != "sub" {
		t.Fatalf("first entry = %+v, want dir sub", listing.Entries[0])
	}
	if listing.Entries[1].Name != "large.jpg" || listing.Entries[1].PhotoID != "id-large" || listing.Entries[1].Thumb != "/api/photos/id-large/thumb" {
		t.Fatalf("second entry = %+v, want large.jpg with photoId/thumb", listing.Entries[1])
	}
	if listing.Entries[2].Name != "mid.jpg" {
		t.Fatalf("third entry = %+v, want mid.jpg", listing.Entries[2])
	}
}

func TestListDirRejectsTraversalAndSymlinkEscape(t *testing.T) {
	root := t.TempDir()
	outside := t.TempDir()
	if err := os.Symlink(outside, filepath.Join(root, "link")); err != nil {
		t.Fatal(err)
	}
	sc, err := New(root, "")
	if err != nil {
		t.Fatal(err)
	}
	for _, bad := range []string{"../", "..", "/etc", "a/../b", "a\\b", "link", "a\x00b"} {
		if _, err := sc.ListDir(bad, 10, nil); !errors.Is(err, ErrBadPath) {
			t.Fatalf("ListDir(%q) err = %v, want ErrBadPath", bad, err)
		}
	}
	if _, err := sc.ListDir("missing", 10, nil); !errors.Is(err, ErrNotFound) {
		t.Fatalf("ListDir(missing) err = %v, want ErrNotFound", err)
	}
}

func TestUnreadableSubdir(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("running as root bypasses directory permissions")
	}
	root := t.TempDir()
	locked := filepath.Join(root, "locked")
	if err := os.Mkdir(locked, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(locked, 0o000); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(locked, 0o700) })

	writeFile(t, filepath.Join(root, "ok", "file.txt"), 42)
	sc, err := New(root, "")
	if err != nil {
		t.Fatal(err)
	}
	tr, err := sc.Tree(true)
	if err != nil {
		t.Fatal(err)
	}
	var found bool
	for _, c := range tr.Root.Children {
		if c.Name == "locked" {
			found = true
			if !c.Unreadable {
				t.Fatal("expected locked dir to be marked unreadable")
			}
		}
	}
	if !found {
		t.Fatal("locked dir missing from tree")
	}
	if _, err := sc.ListDir("locked", 10, nil); !errors.Is(err, ErrPermission) {
		t.Fatalf("ListDir(locked) err = %v, want ErrPermission", err)
	}
}
