package processing

import (
	"bytes"
	"context"
	"database/sql"
	"errors"
	"log"
	"net/url"
	"os"
	"path/filepath"
	"time"

	"piphotos/internal/library"

	"modernc.org/sqlite"
)

const backupFilename = "library-backup.db"

func (s *Service) maintain(ctx context.Context, w window) error {
	ctx, cancel := context.WithDeadline(ctx, w.stop)
	defer cancel()
	day := w.start.Format("2006-01-02")
	var done sql.NullInt64
	if err := s.db.read.QueryRowContext(ctx, "SELECT maintenance_at FROM runs WHERE date=?", day).Scan(&done); err != nil {
		return err
	}
	if done.Valid {
		return nil
	}
	now := time.Now()
	backupState := "unconfigured"
	if s.cfg.Backup != "" {
		if err := s.backup(ctx, w.start.Weekday() == time.Sunday); err != nil {
			backupState = "failed"
			s.recordError("backup", err)
		} else {
			backupState = "ok"
			s.recordError("backup", nil)
		}
	}
	if w.start.Weekday() == time.Sunday {
		if err := quickCheck(ctx, s.db.read); err != nil {
			return err
		}
		s.recordError("digest_sample", s.verifyDigests(ctx, w.start))
	}
	if _, err := s.db.write.ExecContext(ctx, "PRAGMA wal_checkpoint(PASSIVE)"); err != nil {
		return err
	}
	if err := s.removeTemps(now); err != nil {
		s.recordError("cache_cleanup", err)
	}
	if err := s.expirePreviews(ctx, now); err != nil {
		return err
	}
	var completed, failed int
	err := transaction(ctx, s.db.write, func(tx *sql.Tx) error {
		// Expire old derived contributions for confirmed missing files.
		// Any manual record keeps the corresponding photo identity.
		if _, err := tx.ExecContext(ctx, `
			DELETE FROM photos WHERE missing_at<?
			AND NOT EXISTS(SELECT 1 FROM annotations a WHERE photo=photos.id AND (origin<>'suggestion' OR decision IS NOT NULL))
			AND NOT EXISTS(SELECT 1 FROM faces f LEFT JOIN people pe ON pe.id=f.person WHERE f.photo=photos.id AND (f.status='confirmed' OR (pe.name IS NOT NULL AND pe.name<>'')))`,
			now.Add(-s.cfg.MissingGrace).Unix()); err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, "DELETE FROM runs WHERE start_at<?", w.start.AddDate(0, 0, -30).Unix()); err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, `
			UPDATE runs SET maintenance_at=?,
			   completed=(SELECT count(*) FROM jobs WHERE status='completed' AND finished_at>=start_at AND finished_at<end_at),
			   failed=(SELECT count(*) FROM jobs WHERE status='failed' AND finished_at>=start_at AND finished_at<end_at)
			WHERE date=?`, now.Unix(), day); err != nil {
			return err
		}
		if s.cfg.People && s.faces != nil {
			if _, err := consolidatePeopleTx(ctx, tx, s.faces.version, s.cfg.FaceMatchThreshold); err != nil {
				return err
			}
		}
		return tx.QueryRowContext(ctx, "SELECT completed,failed FROM runs WHERE date=?", day).Scan(&completed, &failed)
	})
	if err != nil {
		return err
	}
	log.Printf("processing: nightly_report date=%s completed=%d failed=%d backup=%s", day, completed, failed, backupState)
	return nil
}

func (s *Service) removeTemps(now time.Time) error {
	for _, name := range []string{"small", "large"} {
		matches, err := filepath.Glob(filepath.Join(s.cfg.Cache, name, ".tmp-*"))
		if err != nil {
			return err
		}
		for _, p := range matches {
			info, err := os.Lstat(p)
			if err == nil && info.Mode().IsRegular() && now.Sub(info.ModTime()) > time.Hour {
				if err := os.Remove(p); err != nil && !errors.Is(err, os.ErrNotExist) {
					return err
				}
			}
		}
	}
	return nil
}

func (s *Service) backupMountReady(dir string) bool {
	if s.cfg.Mount == "" {
		return true
	}
	mount, err := resolveDirectory(s.cfg.Mount)
	if err != nil {
		return false
	}
	if !inside(mount, dir) {
		return true
	}
	return s.mount != nil && s.mount()
}

func (s *Service) backup(ctx context.Context, restoreCheck bool) error {
	dir, err := resolveDirectory(s.cfg.Backup)
	if err != nil || overlaps(dir, s.cfg.State) || overlaps(dir, s.lib.Root()) || overlaps(dir, s.cfg.Cache) {
		return errors.New("invalid_backup_path")
	}
	if !s.backupMountReady(dir) {
		return errors.New("backup_destination_unavailable")
	}
	// Require a configured destination to exist. An unplugged volume should
	// never cause the service to create a replacement destination.
	info, err := os.Stat(dir)
	if err != nil || !info.IsDir() || info.Mode().Perm() != 0o700 {
		return errors.New("backup_destination_unavailable")
	}
	f, err := os.CreateTemp(dir, ".piphotos-backup-")
	if err != nil {
		return err
	}
	temp := f.Name()
	defer os.Remove(temp)
	if err := f.Close(); err != nil {
		return err
	}
	dsn := url.URL{Scheme: "file", Path: temp}
	conn, err := s.db.read.Conn(ctx)
	if err != nil {
		return err
	}
	err = conn.Raw(func(driver any) error {
		backuper, ok := driver.(interface {
			NewBackup(string) (*sqlite.Backup, error)
		})
		if !ok {
			return errors.New("backup_unsupported")
		}
		b, err := backuper.NewBackup(dsn.String() + "?_pragma=synchronous(FULL)&_pragma=busy_timeout(500)")
		if err != nil {
			return err
		}
		for {
			if err := ctx.Err(); err != nil {
				b.Finish()
				return err
			}
			more, err := b.Step(64)
			if err != nil {
				b.Finish()
				return err
			}
			if !more {
				return b.Finish()
			}
		}
	})
	conn.Close()
	if err != nil {
		return err
	}
	if err := checkFile(ctx, dsn.String()); err != nil {
		return err
	}
	if restoreCheck {
		if err := testRestore(ctx, s.cfg.State, dsn.String()); err != nil {
			return err
		}
	}
	if err := os.Rename(temp, filepath.Join(dir, backupFilename)); err != nil {
		return err
	}
	parent, err := os.Open(dir)
	if err != nil {
		return err
	}
	defer parent.Close()
	return parent.Sync()
}

func quickCheck(ctx context.Context, db *sql.DB) error {
	var value string
	err := db.QueryRowContext(ctx, "PRAGMA quick_check(1)").Scan(&value)
	if err != nil {
		return err
	}
	if value != "ok" {
		return errors.New("database_quick_check")
	}
	return nil
}

func checkFile(ctx context.Context, uri string) error {
	db, err := sql.Open("sqlite", uri+"?mode=ro&immutable=1")
	if err != nil {
		return err
	}
	defer db.Close()
	return quickCheck(ctx, db)
}

func testRestore(ctx context.Context, state, uri string) error {
	f, err := os.CreateTemp(state, ".restore-check-")
	if err != nil {
		return err
	}
	temp := f.Name()
	defer os.Remove(temp)
	if err := f.Close(); err != nil {
		return err
	}
	dest := url.URL{Scheme: "file", Path: temp}
	source, err := sql.Open("sqlite", uri+"?mode=ro&immutable=1")
	if err != nil {
		return err
	}
	defer source.Close()
	_, err = source.ExecContext(ctx, "VACUUM INTO ?", temp)
	if err != nil {
		return err
	}
	return checkFile(ctx, dest.String())
}

// Re-read a small rotating sample using previously verified exact digests.
func (s *Service) verifyDigests(ctx context.Context, week time.Time) error {
	rows, err := s.db.read.QueryContext(ctx, `
		SELECT p.path,p.size,p.mtime_ns,f.digest FROM fingerprints f
		JOIN photos p ON p.id=f.photo AND p.revision=f.revision
		WHERE p.missing_at IS NULL AND f.version='exact-1' AND f.digest IS NOT NULL AND p.size<=?
		ORDER BY (p.id+?)%257,p.id LIMIT 3`, int64(32<<20), week.Unix()/604800)
	if err != nil {
		return err
	}
	defer rows.Close()
	type sample struct {
		p      library.Photo
		digest []byte
	}
	var samples []sample
	for rows.Next() {
		var v sample
		var mtime int64
		if err := rows.Scan(&v.p.Path, &v.p.Size, &mtime, &v.digest); err != nil {
			return err
		}
		v.p.ModTime = time.Unix(0, mtime)
		samples = append(samples, v)
	}
	if err := rows.Err(); err != nil {
		return err
	}
	if err := rows.Close(); err != nil {
		return err
	}
	for _, v := range samples {
		if !s.matches(&v.p) {
			continue
		}
		full, err := s.lib.Resolve(v.p.Path)
		if err != nil {
			continue
		}
		sum, err := hashOriginal(ctx, full, &v.p)
		if err != nil {
			return err
		}
		if !bytes.Equal(sum, v.digest) {
			return errors.New("digest_sample_mismatch")
		}
	}
	return nil
}

func (s *Service) expirePreviews(ctx context.Context, now time.Time) error {
	if s.preview.Expire == nil {
		return nil
	}
	rows, err := s.db.read.QueryContext(ctx, "SELECT path,size,mtime_ns,format FROM photos WHERE missing_at<?", now.Add(-s.cfg.MissingGrace).Unix())
	if err != nil {
		return err
	}
	defer rows.Close()
	for rows.Next() {
		var p library.Photo
		var stamp int64
		if err := rows.Scan(&p.Path, &p.Size, &stamp, &p.Format); err != nil {
			return err
		}
		if !s.sourceAvailable() {
			return errors.New("source_unavailable")
		}
		if _, err := os.Lstat(filepath.Join(s.lib.Root(), p.Path)); !errors.Is(err, os.ErrNotExist) {
			continue
		}
		p.ModTime = time.Unix(0, stamp)
		if err := s.preview.Expire(&p); err != nil {
			return err
		}
	}
	return rows.Err()
}
