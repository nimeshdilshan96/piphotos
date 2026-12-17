package processing

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"piphotos/internal/library"
	"piphotos/internal/testutil"
)

func testIndex(t *testing.T) (*Service, string) {
	t.Helper()
	root := t.TempDir()
	cache := t.TempDir()
	state := filepath.Join(t.TempDir(), "state")
	lib, err := library.New(root, cache)
	if err != nil {
		t.Fatal(err)
	}
	cfg := Config{Enabled: true, State: state, Cache: cache, Zone: time.UTC, Start: 60, End: 300, MissingGrace: 30 * 24 * time.Hour}
	db, err := openStore(t.Context(), state, root, cache, "")
	if err != nil {
		t.Fatal(err)
	}
	s := &Service{cfg: cfg, ctx: t.Context(), db: db, lib: lib, mount: func() bool { return true }, degraded: map[string]bool{}}
	t.Cleanup(func() { s.db.read.Close(); s.db.write.Close() })
	return s, root
}

func makePhoto(t *testing.T, s *Service, root, rel string, data []byte) *library.Photo {
	t.Helper()
	if err := os.WriteFile(filepath.Join(root, rel), data, 0o600); err != nil {
		t.Fatal(err)
	}
	p, err := s.lib.Add(rel)
	if err != nil {
		t.Fatal(err)
	}
	return p
}

func runSnapshot(t *testing.T, s *Service, photos []*library.Photo, at time.Time, complete bool) {
	t.Helper()
	err := s.scan(t.Context(), snapshot{photos: photos, at: at, complete: complete})
	if complete && err != nil || !complete && err == nil {
		t.Fatalf("complete=%v scan: %v", complete, err)
	}
}

func queryCount(t *testing.T, s *Service, query string) int {
	t.Helper()
	var n int
	if err := s.db.read.QueryRowContext(t.Context(), query).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

func TestScanStabilityAndRetainsMissingOnPartialScan(t *testing.T) {
	s, root := testIndex(t)
	data := testutil.JPEG(t, testutil.Landscape(40, 24), 1, "2022:12:06 10:11:12")
	p := makePhoto(t, s, root, "sample.jpg", data)
	at := time.Now()
	runSnapshot(t, s, []*library.Photo{p}, at, true)
	if got := queryCount(t, s, "SELECT count(*) FROM photos"); got != 0 {
		t.Fatalf("early registration: %d", got)
	}
	runSnapshot(t, s, []*library.Photo{p}, at.Add(time.Second), true)
	if got := queryCount(t, s, "SELECT count(*) FROM photos"); got != 1 {
		t.Fatalf("registered count: %d", got)
	}
	cached := s.restore(p.Path, p.Size, p.ModTime)
	if cached == nil || !cached.Taken.Equal(p.Taken) || cached.Metadata.GPSState != "missing" {
		t.Fatalf("restored metadata: %+v", cached)
	}
	if err := os.Remove(filepath.Join(root, p.Path)); err != nil {
		t.Fatal(err)
	}
	runSnapshot(t, s, nil, at.Add(2*time.Second), false)
	if queryCount(t, s, "SELECT count(*) FROM photos WHERE missing_at IS NULL") != 1 {
		t.Fatal("partial scan retired a photo")
	}
	runSnapshot(t, s, nil, at.Add(3*time.Second), true)
	if queryCount(t, s, "SELECT count(*) FROM photos WHERE missing_at IS NULL") != 0 {
		t.Fatal("complete scan did not retire the missing photo")
	}
}

func TestLeaseReclaimStaleRevisionAndIdempotentUpload(t *testing.T) {
	s, root := testIndex(t)
	ctx := t.Context()
	p := makePhoto(t, s, root, "first.jpg", testutil.JPEG(t, testutil.Landscape(40, 24), 0, ""))
	p.Metadata = library.Metadata{GPSState: "valid", Latitude: 0, Longitude: 79.85, TimeSource: "mtime"}
	s.places = &placeIndex{version: "test"}
	at := time.Now()
	upload := func(p *library.Photo, now time.Time) {
		t.Helper()
		if err := transaction(ctx, s.db.write, func(tx *sql.Tx) error { return s.ingest(ctx, tx, p, now, now, true) }); err != nil {
			t.Fatal(err)
		}
	}
	upload(p, at)
	upload(p, at.Add(time.Second))
	if queryCount(t, s, "SELECT count(*) FROM jobs") != 1 {
		t.Fatal("upload queued the same revision twice")
	}
	first, err := s.claim(ctx, at.Add(2*time.Second), true)
	if err != nil || first == nil {
		t.Fatalf("claim: %v %v", first, err)
	}
	second, err := s.claim(ctx, at.Add(leaseDuration+4*time.Second), true)
	if err != nil || second == nil || first.id != second.id || first.token == second.token {
		t.Fatalf("reclaim: %v %v", second, err)
	}
	var writes int
	r := result{apply: func(context.Context, *sql.Tx) error { writes++; return nil }}
	if err := s.finish(ctx, first, at.Add(leaseDuration+5*time.Second), r); err != nil {
		t.Fatal(err)
	}
	if writes != 0 {
		t.Fatal("expired owner committed")
	}
	p = makePhoto(t, s, root, p.Path, testutil.JPEG(t, testutil.Landscape(48, 24), 0, ""))
	p.Metadata = library.Metadata{GPSState: "valid", Latitude: 0, Longitude: 79.85, TimeSource: "mtime"}
	upload(p, at.Add(leaseDuration+6*time.Second))
	if err := s.finish(ctx, second, at.Add(leaseDuration+7*time.Second), r); err != nil {
		t.Fatal(err)
	}
	if writes != 0 {
		t.Fatal("stale revision committed")
	}
	third, err := s.claim(ctx, at.Add(leaseDuration+8*time.Second), true)
	if err != nil || third == nil || third.revision != 2 {
		t.Fatalf("next revision: %v %v", third, err)
	}
	if err := s.finish(ctx, third, at.Add(leaseDuration+9*time.Second), r); err != nil || writes != 1 {
		t.Fatalf("current finish: writes=%d %v", writes, err)
	}
	status, _ := json.Marshal(s.Status(ctx))
	if strings.Contains(string(status), "first.jpg") || strings.Contains(string(status), "79.85") || strings.Contains(string(status), root) {
		t.Fatalf("private data in status: %s", status)
	}
}

func TestDuplicateAndBackupIncludesCommittedWAL(t *testing.T) {
	s, root := testIndex(t)
	ctx := t.Context()
	at := time.Now()
	data := testutil.JPEG(t, testutil.Landscape(40, 24), 1, "2022:12:06 10:11:12")
	a := makePhoto(t, s, root, "one.jpg", data)
	b := makePhoto(t, s, root, "two.jpg", data)
	runSnapshot(t, s, []*library.Photo{a, b}, at, true)
	runSnapshot(t, s, []*library.Photo{a, b}, at.Add(time.Second), true)
	for range 2 {
		j, err := s.claim(ctx, at.Add(2*time.Second), true)
		if err != nil || j == nil {
			t.Fatalf("exact job: %v %v", j, err)
		}
		r := s.execute(ctx, j)
		if r.status != "" {
			t.Fatalf("exact status=%s code=%s", r.status, r.code)
		}
		if err := s.finish(ctx, j, at.Add(3*time.Second), r); err != nil {
			t.Fatal(err)
		}
	}
	if queryCount(t, s, "SELECT count(*) FROM duplicates WHERE method='exact'") != 1 {
		t.Fatal("missing verified exact match")
	}
	s.cfg.Backup = filepath.Join(t.TempDir(), "backup")
	if err := os.Mkdir(s.cfg.Backup, 0o700); err != nil {
		t.Fatal(err)
	}
	if _, err := s.db.write.ExecContext(ctx, "INSERT INTO settings VALUES ('committed_value','42')"); err != nil {
		t.Fatal(err)
	}
	if err := s.backup(ctx, true); err != nil {
		t.Fatal(err)
	}
	db, err := sql.Open("sqlite", "file:"+filepath.Join(s.cfg.Backup, backupFilename)+"?mode=ro&immutable=1")
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	var value string
	if err = db.QueryRowContext(ctx, "SELECT value FROM settings WHERE key='committed_value'").Scan(&value); err != nil || value != "42" {
		t.Fatalf("snapshot lacks WAL: %q, %v", value, err)
	}
}

func TestSourceIdentityTracksReplacementOfMountDirectory(t *testing.T) {
	s, root := testIndex(t)
	if err := s.initializeSource(t.Context()); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(root, root+"-offline"); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Remove(root); _ = os.Rename(root+"-offline", root) })
	if err := os.Mkdir(root, 0o755); err != nil {
		t.Fatal(err)
	}
	if s.sourceAvailable() {
		t.Fatal("empty replacement accepted as original source")
	}
	if err := s.scan(t.Context(), snapshot{complete: true, at: time.Now()}); err == nil {
		t.Fatal("unavailable mount scanned successfully")
	}
}

func TestDatabaseDoesNotReplaceInvalidFile(t *testing.T) {
	root := t.TempDir()
	cache := t.TempDir()
	state := filepath.Join(t.TempDir(), "private")
	if err := os.Mkdir(state, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(state, "library.db"), []byte("corrupted"), 0o600); err != nil {
		t.Fatal(err)
	}
	if db, err := openStore(t.Context(), state, root, cache, ""); err == nil {
		db.write.Close()
		db.read.Close()
		t.Fatal("damaged state accepted")
	}
	data, err := os.ReadFile(filepath.Join(state, "library.db"))
	if err != nil || string(data) != "corrupted" {
		t.Fatalf("damaged file was changed: %q %v", data, err)
	}
	if _, err := openStore(t.Context(), filepath.Join(root, "state"), root, cache, ""); err == nil {
		t.Fatal("state inside photos was accepted")
	}
	if _, err := os.Stat(filepath.Join(root, "state")); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("invalid state path was created")
	}
}

func TestUnambiguousDigestRetainsIdentityOnMove(t *testing.T) {
	s, root := testIndex(t)
	ctx := t.Context()
	at := time.Now()
	data := testutil.JPEG(t, testutil.Landscape(40, 24), 1, "2022:12:06 10:11:12")
	p := makePhoto(t, s, root, "previous.jpg", data)
	runSnapshot(t, s, []*library.Photo{p}, at, true)
	runSnapshot(t, s, []*library.Photo{p}, at.Add(time.Second), true)
	digest, err := hashOriginal(ctx, filepath.Join(root, p.Path), p)
	if err != nil {
		t.Fatal(err)
	}
	id := queryCount(t, s, "SELECT id FROM photos")
	if _, err := s.db.write.ExecContext(ctx, "INSERT INTO fingerprints VALUES(?,1,'exact-1',?,NULL)", id, digest); err != nil {
		t.Fatal(err)
	}
	if _, err := s.db.write.ExecContext(ctx, "INSERT INTO annotations VALUES(?,1,'manual','','','trees',NULL,'accepted')", id); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(filepath.Join(root, p.Path), filepath.Join(root, "moved.jpg")); err != nil {
		t.Fatal(err)
	}
	moved, err := s.lib.Add("moved.jpg")
	if err != nil {
		t.Fatal(err)
	}
	runSnapshot(t, s, []*library.Photo{moved}, at.Add(2*time.Second), true)
	runSnapshot(t, s, []*library.Photo{moved}, at.Add(3*time.Second), true)
	j, err := s.claim(ctx, at.Add(4*time.Second), true)
	if err != nil || j == nil {
		t.Fatalf("rename job: %v %v", j, err)
	}
	if err := s.finish(ctx, j, at.Add(5*time.Second), s.execute(ctx, j)); err != nil {
		t.Fatal(err)
	}
	if n := queryCount(t, s, "SELECT count(*) FROM photos"); n != 1 {
		t.Fatalf("photo count: %d", n)
	}
	if got := queryCount(t, s, "SELECT id FROM photos WHERE path='moved.jpg' AND missing_at IS NULL"); got != id {
		t.Fatalf("move id: %d, original: %d", got, id)
	}
	if got := queryCount(t, s, "SELECT count(*) FROM annotations WHERE value='trees' AND origin='manual'"); got != 1 {
		t.Fatal("manual annotation missing")
	}
}

func TestBundledPlacesResumeBlockedJob(t *testing.T) {
	s, root := testIndex(t)
	p := makePhoto(t, s, root, "example.jpg", testutil.JPEG(t, testutil.Landscape(32, 16), 0, ""))
	p.Metadata = library.Metadata{GPSState: "valid", Latitude: 59.9139, Longitude: 10.7522, TimeSource: "mtime"}
	now := time.Now()
	scan := func(i int) { runSnapshot(t, s, []*library.Photo{p}, now.Add(time.Duration(i)*time.Second), true) }
	scan(0)
	scan(1)
	if queryCount(t, s, "SELECT count(*) FROM jobs WHERE type='places' AND status='blocked'") != 1 {
		t.Fatal("expected unconfigured legacy job")
	}
	idx, err := openPlaces(Config{PlaceRadiusKM: 25})
	if err != nil {
		t.Fatal(err)
	}
	s.places = idx
	scan(2)
	ctx := t.Context()
	at := now.Add(time.Minute)
	j, err := s.claim(ctx, at, true)
	if err != nil || j == nil || j.kind != "places" {
		t.Fatalf("place job missing: %v", err)
	}
	if err = s.finish(ctx, j, at, s.execute(ctx, j)); err != nil {
		t.Fatal(err)
	}
	scan(3)
	if queryCount(t, s, "SELECT count(*) FROM jobs") != 1 || queryCount(t, s, "SELECT count(*) FROM jobs WHERE status='completed'") != 1 {
		t.Fatal("duplicate or unfinished place job")
	}
	if queryCount(t, s, "SELECT count(*) FROM places WHERE label='Oslo' AND country='NO'") != 1 {
		t.Fatal("city not persisted")
	}
}
