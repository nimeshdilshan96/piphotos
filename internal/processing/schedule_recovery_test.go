package processing

import (
	"bytes"
	"database/sql"
	"os"
	"path/filepath"
	"testing"
	"time"

	"piphotos/internal/library"
	"piphotos/internal/testutil"
)

func TestOverlappingScanNoDuplicateJobs(t *testing.T) {
	s, root := testIndex(t)
	ctx := t.Context()
	s.places = &placeIndex{version: "v1"}
	data := testutil.JPEG(t, testutil.Landscape(40, 24), 1, "2024:05:10 12:00:00")
	p := makePhoto(t, s, root, "overlap.jpg", data)
	p.Metadata = library.Metadata{GPSState: "valid", Latitude: 59.91, Longitude: 10.75, TimeSource: "exif"}
	at := time.Now()

	// Exercise the same path ingestLoop serializes: an immediate upload
	// overlapping with repeated discovery scans (including an older snapshot).
	if err := transaction(ctx, s.db.write, func(tx *sql.Tx) error {
		return s.ingest(ctx, tx, p, at.Add(2*time.Second), at.Add(2*time.Second), true)
	}); err != nil {
		t.Fatal(err)
	}
	runSnapshot(t, s, []*library.Photo{p}, at.Add(time.Second), true)
	runSnapshot(t, s, []*library.Photo{p}, at.Add(3*time.Second), true)
	runSnapshot(t, s, []*library.Photo{p}, at.Add(4*time.Second), true)

	if got := queryCount(t, s, "SELECT count(*) FROM photos WHERE missing_at IS NULL"); got != 1 {
		t.Fatalf("photos = %d, want 1", got)
	}
	if got := queryCount(t, s, "SELECT count(*) FROM jobs"); got != 1 {
		t.Fatalf("jobs = %d, want 1", got)
	}
}

func TestMissedWindowAndMaintenanceIdempotency(t *testing.T) {
	s, _ := testIndex(t)
	ctx := t.Context()
	// After a missed night, windowAt advances cleanly to the next upcoming window.
	missed := time.Date(2026, 12, 18, 6, 0, 0, 0, time.UTC)
	next := windowAt(missed, s.cfg)
	if !next.start.After(missed) || next.start.Day() != 19 {
		t.Fatalf("unexpected next window after missed night: %+v", next)
	}

	now := time.Now().UTC()
	todayWin := windowAt(now, s.cfg)
	// Align window start to the past day so maintenance covers a realistic run.
	oldStart := now.AddDate(0, 0, -35)
	if _, err := s.db.write.ExecContext(ctx, "INSERT INTO runs(date,start_at,end_at,maintenance_at,completed,failed) VALUES(?,?,?,?,5,1)",
		oldStart.Format("2006-01-02"), oldStart.Unix(), oldStart.Add(4*time.Hour).Unix(), oldStart.Add(4*time.Hour).Unix()); err != nil {
		t.Fatal(err)
	}
	// Seed a completed prior run 2 days ago.
	priorStart := todayWin.start.AddDate(0, 0, -2)
	priorStop := todayWin.stop.AddDate(0, 0, -2)
	if _, err := s.db.write.ExecContext(ctx, "INSERT INTO runs(date,start_at,end_at,maintenance_at,completed,failed) VALUES(?,?,?,?,3,0)",
		priorStart.Format("2006-01-02"), priorStart.Unix(), priorStop.Unix(), priorStop.Unix()); err != nil {
		t.Fatal(err)
	}

	// Ensure today's window has a future stop deadline for maintain.
	dayWin := window{start: now.Add(-3 * time.Hour), stop: now.Add(time.Hour), cutoff: now.Add(-15 * time.Minute)}
	if _, done, err := s.startRun(ctx, dayWin); err != nil || done {
		t.Fatalf("startRun today: done=%v err=%v", done, err)
	}
	if err := s.maintain(ctx, dayWin); err != nil {
		t.Fatalf("first maintain: %v", err)
	}
	// Running maintain a second time on the same night must be idempotent.
	if err := s.maintain(ctx, dayWin); err != nil {
		t.Fatalf("second maintain: %v", err)
	}
	if got := queryCount(t, s, "SELECT count(*) FROM runs WHERE date='"+oldStart.Format("2006-01-02")+"'"); got != 0 {
		t.Fatalf("old run was not pruned: %d", got)
	}
	st := s.Status(ctx)
	if len(st.RecentRuns) != 2 || st.LastRun == nil || st.LastRun.Date != dayWin.start.Format("2006-01-02") {
		t.Fatalf("unexpected recent runs: lastRun=%+v recentRuns=%+v", st.LastRun, st.RecentRuns)
	}
}

func TestRetryBackoffAndOwnerRetry(t *testing.T) {
	s, root := testIndex(t)
	ctx := t.Context()
	s.places = &placeIndex{version: "v1"}
	p := makePhoto(t, s, root, "retry.jpg", testutil.JPEG(t, testutil.Landscape(40, 24), 0, ""))
	p.Metadata = library.Metadata{GPSState: "valid", Latitude: 59.91, Longitude: 10.75, TimeSource: "mtime"}
	now := time.Now().Truncate(time.Second)
	runSnapshot(t, s, []*library.Photo{p}, now, true)
	runSnapshot(t, s, []*library.Photo{p}, now.Add(time.Second), true)

	expectedDelays := []time.Duration{5 * time.Minute, 30 * time.Minute, 2 * time.Hour}
	cur := now.Add(2 * time.Second)
	for i, delay := range expectedDelays {
		j, err := s.claim(ctx, cur, true)
		if err != nil || j == nil {
			t.Fatalf("attempt %d claim: %v %v", i+1, j, err)
		}
		if err := s.finish(ctx, j, cur, result{status: "retry", code: "temp_err"}); err != nil {
			t.Fatalf("attempt %d finish: %v", i+1, err)
		}
		var status string
		var attempts, avail int64
		if err := s.db.read.QueryRowContext(ctx, "SELECT status,attempts,available_at FROM jobs WHERE id=?", j.id).Scan(&status, &attempts, &avail); err != nil {
			t.Fatal(err)
		}
		if status != "retry" || attempts != int64(i+1) || avail != cur.Add(delay).Unix() {
			t.Fatalf("attempt %d: status=%s attempts=%d avail=%d want=%d", i+1, status, attempts, avail, cur.Add(delay).Unix())
		}
		cur = cur.Add(delay)
	}

	// Fourth failure transitions to failed.
	j, err := s.claim(ctx, cur, true)
	if err != nil || j == nil {
		t.Fatalf("final claim: %v %v", j, err)
	}
	if err := s.finish(ctx, j, cur, result{status: "retry", code: "temp_err"}); err != nil {
		t.Fatal(err)
	}
	if got := queryCount(t, s, "SELECT count(*) FROM jobs WHERE status='failed'"); got != 1 {
		t.Fatalf("expected failed job after retries exhausted, got %d", got)
	}

	// Owner retry control file resets failed job to retry with attempts=0.
	retryFile := filepath.Join(s.cfg.State, "retry")
	if err := os.WriteFile(retryFile, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	s.localRequests(ctx, cur.Add(time.Minute))
	var status string
	var attempts int
	if err := s.db.read.QueryRowContext(ctx, "SELECT status,attempts FROM jobs WHERE id=?", j.id).Scan(&status, &attempts); err != nil {
		t.Fatal(err)
	}
	if status != "retry" || attempts != 0 {
		t.Fatalf("after owner retry: status=%s attempts=%d", status, attempts)
	}
}

func TestMaintenanceContinuesWhenBackupUnavailable(t *testing.T) {
	s, _ := testIndex(t)
	ctx := t.Context()
	s.cfg.Backup = filepath.Join(t.TempDir(), "missing-backup-dir")
	smallCache := filepath.Join(s.cfg.Cache, "small")
	if err := os.MkdirAll(smallCache, 0o700); err != nil {
		t.Fatal(err)
	}
	staleTemp := filepath.Join(smallCache, ".tmp-old")
	if err := os.WriteFile(staleTemp, []byte("stale"), 0o600); err != nil {
		t.Fatal(err)
	}
	oldTime := time.Now().Add(-2 * time.Hour)
	if err := os.Chtimes(staleTemp, oldTime, oldTime); err != nil {
		t.Fatal(err)
	}

	now := time.Now().UTC()
	w := window{start: now.Add(-3 * time.Hour), stop: now.Add(time.Hour), cutoff: now.Add(-15 * time.Minute)}
	if _, _, err := s.startRun(ctx, w); err != nil {
		t.Fatal(err)
	}
	if err := s.maintain(ctx, w); err != nil {
		t.Fatalf("maintain should continue despite missing backup dir: %v", err)
	}
	if _, err := os.Stat(staleTemp); !os.IsNotExist(err) {
		t.Fatalf("stale temp file was not cleaned: %v", err)
	}
	if got := queryCount(t, s, "SELECT count(*) FROM runs WHERE maintenance_at IS NOT NULL"); got != 1 {
		t.Fatalf("expected maintenance_at to be set, got %d", got)
	}
	if !s.Status(ctx).Degraded {
		t.Fatal("expected degraded status when backup destination is unavailable")
	}
}

func TestReadOnlySourceScanningAndPlaces(t *testing.T) {
	s, root := testIndex(t)
	ctx := t.Context()
	data := testutil.JPEG(t, testutil.Landscape(40, 24), 1, "2024:06:01 10:00:00")
	p := makePhoto(t, s, root, "ro.jpg", data)
	p.Metadata = library.Metadata{GPSState: "valid", Latitude: 59.9139, Longitude: 10.7522, TimeSource: "exif"}
	if err := os.Chmod(root, 0o500); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(root, 0o700) })

	idx, err := openPlaces(Config{PlaceRadiusKM: 25})
	if err != nil {
		t.Fatal(err)
	}
	s.places = idx
	now := time.Now()
	runSnapshot(t, s, []*library.Photo{p}, now, true)
	runSnapshot(t, s, []*library.Photo{p}, now.Add(time.Second), true)

	j, err := s.claim(ctx, now.Add(2*time.Second), true)
	if err != nil || j == nil || j.kind != "places" {
		t.Fatalf("claim places: %v %v", j, err)
	}
	if err := s.finish(ctx, j, now.Add(3*time.Second), s.execute(ctx, j)); err != nil {
		t.Fatal(err)
	}
	if got := queryCount(t, s, "SELECT count(*) FROM places WHERE label='Oslo' AND country='NO'"); got != 1 {
		t.Fatalf("expected Oslo place resolved from read-only source, got %d", got)
	}
	after, err := os.ReadFile(filepath.Join(root, "ro.jpg"))
	if err != nil || !bytes.Equal(after, data) {
		t.Fatalf("original file changed or unreadable: err=%v", err)
	}
}

func TestInitialBackfillRunsDuringDaytimeAndCompletes(t *testing.T) {
	s, root := testIndex(t)
	ctx := t.Context()
	s.cfg.InitialBackfill = true
	s.places = &placeIndex{version: "v1"}
	if done, err := s.initialBackfillDone(ctx); err != nil || done {
		t.Fatalf("initialBackfillDone before = %v err=%v, want false", done, err)
	}
	p := makePhoto(t, s, root, "bf.jpg", testutil.JPEG(t, testutil.Landscape(40, 24), 1, "2024:06:01 10:00:00"))
	p.Metadata = library.Metadata{GPSState: "valid", Latitude: 59.91, Longitude: 10.75, TimeSource: "exif"}
	now := time.Now().Truncate(time.Second)
	runSnapshot(t, s, []*library.Photo{p}, now, true)
	runSnapshot(t, s, []*library.Photo{p}, now.Add(time.Second), true)

	// Before finishing queued jobs, backfill must NOT mark itself done.
	if done, err := s.tryCompleteInitialBackfill(ctx, now); err != nil || done {
		t.Fatalf("completed early with queued job: done=%v err=%v", done, err)
	}
	// Mark backfill active as Service.run does during daytime.
	s.mu.Lock()
	s.backfillActive = true
	s.mu.Unlock()
	if got := s.Status(ctx).Phase; got != "backfill" && got != "overnight" && got != "maintenance" {
		t.Fatalf("unexpected phase during active backfill: %q", got)
	}

	// Claim and finish the job with overnight=true (same flag backfill passes).
	j, err := s.claim(ctx, now.Add(2*time.Second), true)
	if err != nil || j == nil {
		t.Fatalf("claim during backfill = %v %v", j, err)
	}
	if err := s.finish(ctx, j, now.Add(3*time.Second), result{status: "completed"}); err != nil {
		t.Fatal(err)
	}

	// Once scanned and queue is empty, backfill marks itself done persistently.
	if done, err := s.tryCompleteInitialBackfill(ctx, now.Add(4*time.Second)); err != nil || !done {
		t.Fatalf("expected initial backfill completion: done=%v err=%v", done, err)
	}
	if done, err := s.initialBackfillDone(ctx); err != nil || !done {
		t.Fatalf("initialBackfillDone after = %v err=%v, want true", done, err)
	}
}
