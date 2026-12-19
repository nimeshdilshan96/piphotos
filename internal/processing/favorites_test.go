package processing

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"piphotos/internal/library"
)

func TestFavoritesPersistenceTagIsolationAndRestore(t *testing.T) {
	s, root := testIndex(t)
	ctx := t.Context()

	full := filepath.Join(root, "fav.jpg")
	if err := os.WriteFile(full, []byte("img"), 0o600); err != nil {
		t.Fatal(err)
	}
	fi, err := os.Stat(full)
	if err != nil {
		t.Fatal(err)
	}
	p := &library.Photo{ID: library.EncodeID("fav.jpg"), Path: "fav.jpg", Name: "fav.jpg", Size: fi.Size(), ModTime: fi.ModTime()}
	if _, err := s.db.write.Exec(`
		INSERT INTO photos(id,path,album,size,mtime_ns,revision,format,width,height,taken_ns,time_source,observed_at)
		VALUES (1,?,'',?,?,1,'jpeg',100,100,1,'mtime',1)`,
		p.Path, p.Size, p.ModTime.UnixNano()); err != nil {
		t.Fatal(err)
	}

	// Initially empty.
	data, err := s.Favorites(ctx, []*library.Photo{p})
	if err != nil || data.State != "ready" || len(data.Photos) != 0 {
		t.Fatalf("initial Favorites = %+v err=%v", data, err)
	}

	// Favorite photo.
	fav, err := s.SetFavorite(ctx, p, true)
	if err != nil || !fav {
		t.Fatalf("SetFavorite(true) = %v err=%v", fav, err)
	}
	// Idempotent re-favorite.
	if fav, err = s.SetFavorite(ctx, p, true); err != nil || !fav {
		t.Fatalf("repeat SetFavorite(true) = %v err=%v", fav, err)
	}

	data, err = s.Favorites(ctx, []*library.Photo{p})
	if err != nil || len(data.Photos) != 1 || data.Photos[0] != p.ID {
		t.Fatalf("Favorites after set = %+v err=%v", data, err)
	}
	raw, _ := json.Marshal(data)
	for _, forbidden := range []string{"fav.jpg", root} {
		if strings.Contains(string(raw), forbidden) {
			t.Fatalf("leaked private path %q in favorites response: %s", forbidden, raw)
		}
	}

	// Favorites must never appear in Tags or PhotoTags.
	tags, err := s.Tags(ctx, []*library.Photo{p})
	if err != nil || len(tags.Tags) != 0 {
		t.Fatalf("Tags leaked favorite row: %+v err=%v", tags, err)
	}
	ptags, err := s.PhotoTags(ctx, p)
	if err != nil || len(ptags) != 0 {
		t.Fatalf("PhotoTags leaked favorite row: %+v err=%v", ptags, err)
	}

	// Verify favorites survive SQLite backup + RestoreState.
	backupPath := filepath.Join(t.TempDir(), "fav-backup.db")
	if _, err := s.db.write.ExecContext(ctx, "VACUUM INTO ?", backupPath); err != nil {
		t.Fatal(err)
	}
	restoreDir := filepath.Join(t.TempDir(), "restored-state")
	if err := RestoreState(ctx, backupPath, restoreDir, root, s.cfg.Cache); err != nil {
		t.Fatalf("RestoreState failed: %v", err)
	}
	rst, err := openStore(ctx, restoreDir, root, s.cfg.Cache, "")
	if err != nil {
		t.Fatal(err)
	}
	defer rst.read.Close()
	defer rst.write.Close()
	var n int
	if err := rst.read.QueryRow(`SELECT count(*) FROM annotations WHERE origin='favorite' AND decision='accepted'`).Scan(&n); err != nil || n != 1 {
		t.Fatalf("restored favorite count = %d err=%v, want 1", n, err)
	}

	// Unfavorite photo.
	fav, err = s.SetFavorite(ctx, p, false)
	if err != nil || fav {
		t.Fatalf("SetFavorite(false) = %v err=%v", fav, err)
	}
	data, err = s.Favorites(ctx, []*library.Photo{p})
	if err != nil || len(data.Photos) != 0 {
		t.Fatalf("Favorites after unset = %+v err=%v", data, err)
	}
}
