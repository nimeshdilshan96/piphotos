package library

import (
	"bytes"
	"image"
	"image/color"
	"image/jpeg"
	"os"
	"path/filepath"
	"testing"
)

func testJPEG(t *testing.T) []byte {
	t.Helper()
	img := image.NewRGBA(image.Rect(0, 0, 16, 16))
	img.Set(0, 0, color.RGBA{255, 0, 0, 255})
	var buf bytes.Buffer
	if err := jpeg.Encode(&buf, img, nil); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

func TestTrashLifecycleAndTraversalRejection(t *testing.T) {
	root := t.TempDir()
	data := testJPEG(t)
	albumDir := filepath.Join(root, "Trips")
	if err := os.MkdirAll(albumDir, 0o755); err != nil {
		t.Fatal(err)
	}
	origPath := filepath.Join(albumDir, "a.jpg")
	if err := os.WriteFile(origPath, data, 0o600); err != nil {
		t.Fatal(err)
	}
	lib, err := New(root)
	if err != nil {
		t.Fatal(err)
	}
	if err := lib.Scan(); err != nil {
		t.Fatal(err)
	}
	if len(lib.All()) != 1 {
		t.Fatalf("expected 1 photo, got %d", len(lib.All()))
	}
	p := lib.All()[0]

	// Trash moves file into .trash and removes from index immediately.
	if err := lib.Trash(p.ID); err != nil {
		t.Fatal(err)
	}
	if len(lib.All()) != 0 {
		t.Fatalf("expected 0 active photos after Trash, got %d", len(lib.All()))
	}
	if _, err := os.Stat(origPath); !os.IsNotExist(err) {
		t.Fatalf("original file still exists after Trash: %v", err)
	}
	// Rescan must skip .trash.
	if err := lib.Scan(); err != nil {
		t.Fatal(err)
	}
	if len(lib.All()) != 0 {
		t.Fatalf("Scan must ignore .trash, got %d photos", len(lib.All()))
	}

	items, err := lib.TrashList()
	if err != nil || len(items) != 1 || items[0].Name != "a.jpg" || items[0].Album != "Trips" {
		t.Fatalf("TrashList = %+v err=%v", items, err)
	}
	// Reject path traversal ID.
	if _, _, err := lib.ResolveTrash(EncodeID("../secret.jpg")); err == nil {
		t.Fatal("expected traversal ID rejected")
	}

	// Non-clobbering restore: place a different file at original path first.
	if err := os.WriteFile(origPath, data, 0o600); err != nil {
		t.Fatal(err)
	}
	restored, err := lib.RestoreTrash(items[0].ID)
	if err != nil {
		t.Fatal(err)
	}
	if restored.Name != "a-2.jpg" {
		t.Fatalf("expected non-clobbering restore name a-2.jpg, got %s", restored.Name)
	}
	if items, err = lib.TrashList(); err != nil || len(items) != 0 {
		t.Fatalf("expected empty trash after restore, got %+v err=%v", items, err)
	}

	// PurgeTrash and EmptyTrash permanently delete files from .trash.
	if err := lib.Scan(); err != nil {
		t.Fatal(err)
	}
	if len(lib.All()) != 2 {
		t.Fatalf("expected 2 active photos after restore, got %d", len(lib.All()))
	}
	id1, id2 := lib.All()[0].ID, lib.All()[1].ID
	if err := lib.Trash(id1); err != nil {
		t.Fatal(err)
	}
	if err := lib.Trash(id2); err != nil {
		t.Fatal(err)
	}
	items, err = lib.TrashList()
	if err != nil || len(items) != 2 {
		t.Fatalf("expected 2 trashed items, got %d err=%v", len(items), err)
	}
	if rel, err := lib.PurgeTrash(items[0].ID); err != nil || rel == "" {
		t.Fatalf("PurgeTrash = %q err=%v", rel, err)
	}
	deleted, err := lib.EmptyTrash()
	if err != nil || len(deleted) != 1 {
		t.Fatalf("EmptyTrash = %v err=%v, want 1 path", deleted, err)
	}
	if items, err = lib.TrashList(); err != nil || len(items) != 0 {
		t.Fatalf("expected empty trash after EmptyTrash, got %+v err=%v", items, err)
	}
}
