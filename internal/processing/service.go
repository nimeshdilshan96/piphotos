package processing

import (
	"context"
	"database/sql"
	"errors"
	"log"
	"os"
	"path/filepath"
	"sync"
	"sync/atomic"
	"time"

	"piphotos/internal/library"
)

type Preview struct {
	Version  string
	Ready    func(*library.Photo) bool
	Path     func(*library.Photo) string
	Generate func(context.Context, *library.Photo) (bool, error)
	Busy     func() bool
	Expire   func(*library.Photo) error
}

type Service struct {
	cfg            Config
	ctx            context.Context
	db             *store
	lib            *library.Library
	preview        Preview
	previewVersion string
	places         *placeIndex
	tagger         *tagger
	faces          *faceDetector
	mount          func() bool
	sourceKey      atomic.Pointer[string]
	uploads        chan *library.Photo
	snapshots      chan snapshot
	wg             sync.WaitGroup

	mu          sync.Mutex
	pause       string
	degraded    map[string]bool
	storage     []Volume
	manualUntil    time.Time
	backfillActive bool
	slots          int
	nextKind    int
}

func Start(ctx context.Context, cfg Config, lib *library.Library, preview Preview) (*Service, error) {
	mount, err := sourceMount(cfg.Mount, lib.Root())
	if err != nil {
		return nil, err
	}
	db, err := openStore(ctx, cfg.State, lib.Root(), cfg.Cache, cfg.Backup)
	if err != nil {
		return nil, err
	}
	state, err := resolveDirectory(cfg.State)
	if err != nil {
		db.read.Close()
		db.write.Close()
		return nil, err
	}
	cfg.State = state
	cfg.Cache, err = absolute(cfg.Cache)
	if err != nil {
		db.read.Close()
		db.write.Close()
		return nil, err
	}
	s := &Service{
		cfg: cfg, ctx: ctx, db: db, lib: lib, preview: preview, previewVersion: preview.Version,
		mount: mount, uploads: make(chan *library.Photo, 128), snapshots: make(chan snapshot, 1), degraded: map[string]bool{},
	}
	s.places, err = openPlaces(cfg)
	s.recordError("places_configuration", err)
	s.tagger, err = openTagger(cfg)
	s.recordError("tags_configuration", err)
	if s.tagger != nil {
		_, err := db.write.ExecContext(ctx, `
		UPDATE jobs SET status='queued',available_at=?,error_code=NULL
		WHERE type='tags' AND status='blocked' AND version=?`, time.Now().Unix(), s.tagger.version)
		s.recordError("tags_unblock", err)
	}
	s.faces, err = openFaceDetector(cfg)
	s.recordError("faces_configuration", err)
	if s.faces != nil {
		_, err := db.write.ExecContext(ctx, `
		UPDATE jobs SET status='queued',available_at=?,error_code=NULL
		WHERE type='faces' AND status='blocked' AND version=?`, time.Now().Unix(), s.faces.version)
		s.recordError("faces_unblock", err)
	}
	var expected string
	if err := db.read.QueryRowContext(ctx, "SELECT value FROM settings WHERE key='source_identity'").Scan(&expected); err == nil {
		s.sourceKey.Store(&expected)
	} else if err != sql.ErrNoRows {
		db.read.Close()
		db.write.Close()
		return nil, err
	}
	lib.Observe(s.submitSnapshot, s.submitUpload, s.restore, s.sourceAvailable)
	s.wg.Go(func() { s.ingestLoop(ctx) })
	s.wg.Go(func() { s.run(ctx) })
	return s, nil
}

func (s *Service) Close() {
	s.wg.Wait()
	s.db.read.Close()
	s.db.write.Close()
}

func (s *Service) sourceAvailable() bool {
	if s.mount == nil || !s.mount() {
		return false
	}
	key, err := sourceIdentity(s.lib.Root(), s.cfg.Mount != "")
	if err != nil {
		return false
	}
	expected := s.sourceKey.Load()
	return expected == nil || *expected == key
}

func (s *Service) initializeSource(ctx context.Context) error {
	if s.sourceKey.Load() != nil {
		return nil
	}
	if !s.mount() {
		return errors.New("source_unavailable")
	}
	key, err := sourceIdentity(s.lib.Root(), s.cfg.Mount != "")
	if err != nil {
		return err
	}
	_, err = s.db.write.ExecContext(ctx, "INSERT INTO settings VALUES ('source_identity',?) ON CONFLICT DO NOTHING", key)
	if err != nil {
		return err
	}
	var expected string
	if err := s.db.read.QueryRowContext(ctx, "SELECT value FROM settings WHERE key='source_identity'").Scan(&expected); err != nil {
		return err
	}
	s.sourceKey.Store(&expected)
	if expected != key {
		return errors.New("source_identity_mismatch")
	}
	return nil
}

func (s *Service) recordError(code string, err error) {
	if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) && s.ctx.Err() != nil {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if err != nil {
		if !s.degraded[code] {
			log.Printf("processing: %s", code)
		}
		s.degraded[code] = true
	} else {
		delete(s.degraded, code)
	}
}

func (s *Service) resources() (string, []Volume) {
	var storage []Volume
	reason := ""
	for _, loc := range []struct{ name, path string }{{"state", s.cfg.State}, {"cache", s.cfg.Cache}} {
		v, err := volume(loc.name, loc.path)
		if err != nil {
			reason = "storage-unavailable"
		} else {
			storage = append(storage, v)
			if v.FreeBytes < max(1<<30, v.TotalBytes/20) {
				reason = "low-disk"
			}
		}
	}
	switch {
	case time.Now().UTC().Year() < 2020:
		reason = "clock-unavailable"
	case !s.sourceAvailable():
		reason = "source-unavailable"
	case reason != "":
	case s.preview.Busy != nil && s.preview.Busy():
		reason = "foreground-preview"
	default:
		reason = platformPressure()
	}
	return reason, storage
}

func (s *Service) run(ctx context.Context) {
	ticker := time.NewTicker(2 * time.Second)
	defer ticker.Stop()
	healthyAfter := time.Time{}
	manualUntil := time.Time{}
	backfill := false
	if s.cfg.InitialBackfill {
		done, err := s.initialBackfillDone(ctx)
		s.recordError("initial_backfill_check", err)
		backfill = err == nil && !done
	}
	night, maintenanceFinished := "", false
	defer func() {
		cleanup, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		defer cancel()
		s.db.write.ExecContext(cleanup, "PRAGMA wal_checkpoint(PASSIVE)")
	}()
	for {
		if ctx.Err() != nil {
			return
		}
		now := time.Now()
		w := windowAt(now, s.cfg)
		phase := phaseAt(now, w)
		if phase != "daytime" && night != w.start.Format("2006-01-02") {
			n, done, err := s.startRun(ctx, w)
			s.recordError("run_start", err)
			if err == nil {
				night, maintenanceFinished = n, done
			}
		}
		runNow, backupNow := s.localRequests(ctx, now)
		if runNow {
			manualUntil = now.Add(15 * time.Minute)
		}
		reason, storage := s.resources()
		if reason != "" && reason != "foreground-preview" {
			healthyAfter = now.Add(10 * time.Second)
		}
		if reason == "" && now.Before(healthyAfter) {
			reason = "recovering-resources"
		}
		if s.ownerPaused() {
			reason = "owner-paused"
		}
		s.mu.Lock()
		s.manualUntil = manualUntil
		s.backfillActive = backfill
		s.pause, s.storage = reason, storage
		s.mu.Unlock()
		if backupNow {
			s.runManualBackup(ctx)
		}
		progress := false
		if phase == "maintenance" && !maintenanceFinished && night == w.start.Format("2006-01-02") && reason == "" {
			err := s.maintain(ctx, w)
			s.recordError("maintenance", err)
			maintenanceFinished = err == nil
		}
		manual := now.Before(manualUntil)
		if reason == "" && phase != "maintenance" {
			overnight := phase == "overnight" && !maintenanceFinished
			j, err := s.claim(ctx, now, overnight || manual || backfill)
			s.recordError("claim", err)
			if err == nil && j != nil {
				jobCtx := ctx
				cancel := func() {}
				if overnight {
					jobCtx, cancel = context.WithDeadline(ctx, w.cutoff)
				} else if manual {
					jobCtx, cancel = context.WithDeadline(ctx, manualUntil)
				}
				s.process(jobCtx, ctx, j)
				cancel()
				progress = true
			} else if err == nil && j == nil && backfill {
				done, cerr := s.tryCompleteInitialBackfill(ctx, now)
				s.recordError("initial_backfill_done", cerr)
				if cerr == nil && done {
					backfill = false
					s.mu.Lock()
					s.backfillActive = false
					s.mu.Unlock()
				}
			}
		}

		if progress {
			continue
		}
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		}
	}
}

func (s *Service) initialBackfillDone(ctx context.Context) (bool, error) {
	var v string
	err := s.db.read.QueryRowContext(ctx, `SELECT value FROM settings WHERE key='initial_backfill_done'`).Scan(&v)
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}
	return v != "", err
}

func (s *Service) tryCompleteInitialBackfill(ctx context.Context, now time.Time) (bool, error) {
	var scanned, pending int
	if err := s.db.read.QueryRowContext(ctx, `
		SELECT (SELECT count(*) FROM settings WHERE key='last_scan'),
		       (SELECT count(*) FROM jobs WHERE status IN ('queued','running','retry'))`).Scan(&scanned, &pending); err != nil {
		return false, err
	}
	if scanned == 0 || pending > 0 {
		return false, nil
	}
	_, err := s.db.write.ExecContext(ctx, `
		INSERT INTO settings(key,value) VALUES('initial_backfill_done',?)
		ON CONFLICT(key) DO UPDATE SET value=excluded.value`, now.UTC().Format(time.RFC3339))
	return err == nil, err
}

func phaseAt(now time.Time, w window) string {
	switch {
	case now.Before(w.start) || !now.Before(w.stop):
		return "daytime"
	case !now.Before(w.cutoff):
		return "maintenance"
	default:
		return "overnight"
	}
}

func (s *Service) startRun(ctx context.Context, w window) (string, bool, error) {
	day := w.start.Format("2006-01-02")
	if _, err := s.db.write.ExecContext(ctx, "INSERT OR IGNORE INTO runs(date,start_at,end_at) VALUES (?,?,?)", day, w.start.Unix(), w.stop.Unix()); err != nil {
		return "", false, err
	}
	var done sql.NullInt64
	err := s.db.read.QueryRowContext(ctx, "SELECT maintenance_at FROM runs WHERE date=?", day).Scan(&done)
	return day, done.Valid, err
}

func (s *Service) ownerPaused() bool {
	info, err := os.Lstat(filepath.Join(s.cfg.State, "pause"))
	return err == nil && info.Mode().IsRegular()
}

func (s *Service) localRequests(ctx context.Context, now time.Time) (bool, bool) {
	retry := filepath.Join(s.cfg.State, "retry")
	if info, err := os.Lstat(retry); err == nil && info.Mode().IsRegular() {
		_, err := s.db.write.ExecContext(ctx, `
			UPDATE jobs SET status='retry',attempts=0,available_at=?,error_code=NULL,finished_at=NULL
			WHERE status='failed' AND EXISTS (SELECT 1 FROM photos p WHERE p.id=jobs.photo AND p.revision=jobs.revision AND p.missing_at IS NULL)`, now.Unix())
		if err == nil {
			err = os.Remove(retry)
		}
		s.recordError("retry_request", err)
	}
	runNow := false
	run := filepath.Join(s.cfg.State, "run-now")
	if info, err := os.Lstat(run); err == nil && info.Mode().IsRegular() {
		err := os.Remove(run)
		s.recordError("run_request", err)
		runNow = err == nil
	}
	backupNow := false
	backup := filepath.Join(s.cfg.State, "backup-now")
	if info, err := os.Lstat(backup); err == nil && info.Mode().IsRegular() {
		err := os.Remove(backup)
		s.recordError("backup_request", err)
		backupNow = err == nil
	}
	return runNow, backupNow
}

// InNightWindow reports whether local time is currently inside the configured
// overnight processing window. It does no disk or database I/O.
func (s *Service) InNightWindow() bool {
	now := time.Now()
	return phaseAt(now, windowAt(now, s.cfg)) == "overnight"
}

func (s *Service) runManualBackup(ctx context.Context) {
	if s.cfg.Backup == "" {
		log.Print("processing: backup_not_configured")
		return
	}
	bctx, cancel := context.WithTimeout(ctx, 5*time.Minute)
	defer cancel()
	s.recordError("backup", s.backup(bctx, true))
}

func absolute(path string) (string, error) {
	abs, err := filepath.Abs(path)
	if err != nil {
		return "", err
	}
	return filepath.EvalSymlinks(abs)
}
