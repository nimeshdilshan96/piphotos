package processing

import (
	"context"
	"database/sql"
	"errors"
	"os"
	"path"
	"time"

	"piphotos/internal/library"
)

const extractionVersion = "1"

type snapshot struct {
	photos   []*library.Photo
	complete bool
	at       time.Time
}

// Existing gallery reads fall back to the original scanner on a cache miss,
// or if the private index is unavailable.
func (s *Service) restore(rel string, size int64, mtime time.Time) *library.Photo {
	ctx, cancel := context.WithTimeout(s.ctx, 20*time.Millisecond)
	defer cancel()
	p := &library.Photo{ID: library.EncodeID(rel), Path: rel, Name: path.Base(rel), Size: size, ModTime: mtime}
	var capture int64
	var offset sql.NullInt64
	var lat, lon sql.NullFloat64
	err := s.db.read.QueryRowContext(ctx, `
		SELECT p.album,p.taken_ns,p.width,p.height,p.format,p.time_source,p.utc_offset,
		       l.gps_state,l.latitude,l.longitude
		FROM photos p JOIN locations l ON l.photo=p.id AND l.revision=p.revision
		WHERE p.path=? AND p.size=? AND p.mtime_ns=? AND l.extraction_version=?`,
		rel, size, mtime.UnixNano(), extractionVersion).
		Scan(&p.Album, &capture, &p.Width, &p.Height, &p.Format, &p.Metadata.TimeSource, &offset,
			&p.Metadata.GPSState, &lat, &lon)
	if err != nil {
		return nil
	}
	p.Taken = time.Unix(0, capture)
	if offset.Valid {
		value := int(offset.Int64)
		p.Metadata.UTCOffset = &value
	}
	p.Metadata.Latitude, p.Metadata.Longitude = lat.Float64, lon.Float64
	return p
}

func (s *Service) submitSnapshot(photos []*library.Photo, complete bool) {
	select {
	case s.snapshots <- snapshot{photos, complete, time.Now()}:
	default:
		s.lib.Trigger()
	}
}

func (s *Service) submitUpload(photo *library.Photo) {
	select {
	case s.uploads <- photo:
	default:
		// The gallery has already published the finalized file. Its scan
		// will reconcile overflow if the upload stream exceeds this buffer.
		s.lib.Trigger()
	}
}

func (s *Service) ingestLoop(ctx context.Context) {
	for {
		select {
		case <-ctx.Done():
			return
		case p := <-s.uploads:
			if s.sourceAvailable() && s.matches(p) {
				if err := s.initializeSource(ctx); err != nil {
					s.recordError("upload_index", err)
					continue
				}
				now := time.Now()
				err := transaction(ctx, s.db.write, func(tx *sql.Tx) error { return s.ingest(ctx, tx, p, now, now, true) })
				s.recordError("upload_index", err)
				if err != nil && ctx.Err() == nil {
					s.lib.Trigger()
				}
			}
		case scans := <-s.snapshots:
			err := s.scan(ctx, scans)
			s.recordError("scan", err)
		}
	}
}

func (s *Service) scan(ctx context.Context, scan snapshot) error {
	if !s.sourceAvailable() {
		return errors.New("source_unavailable")
	}
	if err := s.initializeSource(ctx); err != nil {
		return err
	}
	at := time.Now()
	for start := 0; start < len(scan.photos); start += 32 {
		batch := scan.photos[start:min(start+32, len(scan.photos))]
		if err := transaction(ctx, s.db.write, func(tx *sql.Tx) error {
			for _, p := range batch {
				if err := s.ingest(ctx, tx, p, scan.at, at, false); err != nil {
					return err
				}
			}
			return nil
		}); err != nil {
			return err
		}
	}
	if !scan.complete || !s.sourceAvailable() {
		return errors.New("source_scan_incomplete")
	}
	return transaction(ctx, s.db.write, func(tx *sql.Tx) error {
		if _, err := tx.ExecContext(ctx, "UPDATE photos SET missing_at=? WHERE observed_at<? AND missing_at IS NULL", at.Unix(), scan.at.UnixNano()); err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, "DELETE FROM observations WHERE scan<?", scan.at.UnixNano()); err != nil {
			return err
		}
		_, err := tx.ExecContext(ctx, "INSERT INTO settings VALUES ('last_scan',?) ON CONFLICT(key) DO UPDATE SET value=excluded.value", at.Unix())
		return err
	})
}

func (s *Service) ingest(ctx context.Context, tx *sql.Tx, p *library.Photo, scan, now time.Time, upload bool) error {
	var id, size, mtime, revision, observed int64
	var missing sql.NullInt64
	var extraction string
	err := tx.QueryRowContext(ctx, `
		SELECT p.id,p.size,p.mtime_ns,p.revision,p.observed_at,p.missing_at,l.extraction_version
		FROM photos p JOIN locations l ON l.photo=p.id AND l.revision=p.revision WHERE p.path=?`, p.Path).
		Scan(&id, &size, &mtime, &revision, &observed, &missing, &extraction)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return err
	}
	exists := err == nil
	if exists && observed > scan.UnixNano() {
		return nil
	}
	stamp := p.ModTime.UnixNano()
	sameContent := exists && size == p.Size && mtime == stamp && !missing.Valid
	if sameContent && extraction == extractionVersion {
		if _, err := tx.ExecContext(ctx, "UPDATE photos SET observed_at=? WHERE id=?", scan.UnixNano(), id); err != nil {
			return err
		}
		return s.enqueueStages(ctx, tx, p, id, revision, now, upload)
	}
	if !s.matches(p) {
		// Do not mark the previous revision missing merely because its
		// replacement is still changing during this scan.
		if exists {
			_, err := tx.ExecContext(ctx, "UPDATE photos SET observed_at=? WHERE id=?", scan.UnixNano(), id)
			return err
		}
		return nil
	}
	if !upload && !sameContent {
		var previous int64
		err = tx.QueryRowContext(ctx, "SELECT scan FROM observations WHERE path=? AND size=? AND mtime_ns=?", p.Path, p.Size, stamp).Scan(&previous)
		if err != nil && !errors.Is(err, sql.ErrNoRows) {
			return err
		}
		if err != nil || previous == scan.UnixNano() {
			if exists {
				if _, err = tx.ExecContext(ctx, "UPDATE photos SET observed_at=? WHERE id=?", scan.UnixNano(), id); err != nil {
					return err
				}
			}
			_, err = tx.ExecContext(ctx, `
				INSERT INTO observations VALUES (?,?,?,?)
				ON CONFLICT(path) DO UPDATE SET size=excluded.size,mtime_ns=excluded.mtime_ns,scan=excluded.scan`,
				p.Path, p.Size, stamp, scan.UnixNano())
			return err
		}
	}
	if !exists {
		result, err := tx.ExecContext(ctx, `
			INSERT INTO photos(path,album,size,mtime_ns,revision,format,width,height,taken_ns,time_source,utc_offset,observed_at)
			VALUES (?,?,?,?,1,?,?,?,?,?,?,?)`,
			p.Path, p.Album, p.Size, stamp, p.Format, p.Width, p.Height, p.Taken.UnixNano(), p.Metadata.TimeSource, p.Metadata.UTCOffset, scan.UnixNano())
		if err != nil {
			return err
		}
		id, err = result.LastInsertId()
		if err != nil {
			return err
		}
		revision = 1
	} else {
		if !sameContent {
			revision++
		}
		if _, err = tx.ExecContext(ctx, `
			UPDATE photos SET size=?,mtime_ns=?,revision=?,format=?,width=?,height=?,taken_ns=?,time_source=?,
			utc_offset=?,observed_at=?,missing_at=NULL WHERE id=?`,
			p.Size, stamp, revision, p.Format, p.Width, p.Height, p.Taken.UnixNano(), p.Metadata.TimeSource, p.Metadata.UTCOffset, scan.UnixNano(), id); err != nil {
			return err
		}
	}
	if _, err := tx.ExecContext(ctx, "DELETE FROM observations WHERE path=?", p.Path); err != nil {
		return err
	}
	var lat, lon any
	if p.Metadata.GPSState == "valid" {
		lat, lon = p.Metadata.Latitude, p.Metadata.Longitude
	}
	if _, err = tx.ExecContext(ctx, `
		INSERT INTO locations(photo,revision,gps_state,latitude,longitude,extraction_version,resolution) VALUES (?,?,?,?,?,?,?)
		ON CONFLICT(photo,revision) DO UPDATE SET gps_state=excluded.gps_state,latitude=excluded.latitude,longitude=excluded.longitude,
		extraction_version=excluded.extraction_version,resolution=excluded.resolution,dataset_version=NULL,place=NULL`,
		id, revision, p.Metadata.GPSState, lat, lon, extractionVersion, "unresolved"); err != nil {
		return err
	}
	if _, err = tx.ExecContext(ctx, `
		INSERT INTO jobs(type,photo,revision,version,priority,enqueued_at,available_at,status)
		SELECT 'duplicates',id,revision,'exact-1',?, ?,?,'queued'
		FROM photos b WHERE b.size=? AND b.missing_at IS NULL
		AND EXISTS(SELECT 1 FROM photos a WHERE a.size=b.size AND a.id<>b.id
	AND (a.missing_at IS NULL OR EXISTS (SELECT 1 FROM fingerprints f WHERE f.photo=a.id
		AND f.revision=a.revision AND f.version='exact-1' AND f.digest IS NOT NULL)))
		ON CONFLICT DO NOTHING`, boolInt(upload), now.Unix(), now.Unix(), p.Size); err != nil {
		return err
	}
	return s.enqueueStages(ctx, tx, p, id, revision, now, upload)
}

func (s *Service) enqueueStages(ctx context.Context, tx *sql.Tx, p *library.Photo, id, revision int64, now time.Time, upload bool) error {
	priority := 0
	if upload {
		priority = 1
	}
	if p.Metadata.GPSState == "valid" {
		status := "queued"
		version := "no-dataset"
		if s.places == nil {
			status = "blocked"
		} else {
			version = s.places.version
		}
		if err := enqueue(ctx, tx, "places", id, revision, version, priority, now, status); err != nil {
			return err
		}
		if version != "no-dataset" {
			if _, err := tx.ExecContext(ctx, "DELETE FROM jobs WHERE photo=? AND revision=? AND type='places' AND status='blocked' AND version='no-dataset'", id, revision); err != nil {
				return err
			}
		}
	}
	if s.cfg.Previews {
		if err := enqueue(ctx, tx, "preview", id, revision, s.previewVersion, priority, now, "queued"); err != nil {
			return err
		}
		if !s.preview.Ready(p) {
			if _, err := tx.ExecContext(ctx, `
		UPDATE jobs SET status='queued', attempts=0,available_at=?,finished_at=NULL
		WHERE type='preview' AND photo=? AND revision=? AND version=? AND status='completed'`,
				now.Unix(), id, revision, s.previewVersion); err != nil {
				return err
			}
		}
	}
	if s.cfg.Previews {
		if err := enqueue(ctx, tx, "duplicates", id, revision, "1", priority, now, "queued"); err != nil {
			return err
		}
	}
	if s.tagger != nil {
		if err := enqueue(ctx, tx, "tags", id, revision, s.tagger.version, priority, now, "queued"); err != nil {
			return err
		}
	} else if s.cfg.TagsProvider != "" || s.cfg.TagsModel != "" {
		if err := enqueue(ctx, tx, "tags", id, revision, "no-model", priority, now, "blocked"); err != nil {
			return err
		}
	}
	if s.faces != nil {
		return enqueue(ctx, tx, "faces", id, revision, s.faces.version, priority, now, "queued")
	}
	if s.cfg.People && (s.cfg.FaceProvider != "" || s.cfg.FaceModel != "") {
		return enqueue(ctx, tx, "faces", id, revision, "no-model", priority, now, "blocked")
	}
	return nil
}

func enqueue(ctx context.Context, tx *sql.Tx, kind string, id, revision int64, version string, priority int, now time.Time, status string) error {
	_, err := tx.ExecContext(ctx, `
		INSERT INTO jobs(type,photo,revision,version,priority,enqueued_at,available_at,status) VALUES (?,?,?,?,?,?,?,?)
		ON CONFLICT(type,photo,revision,version) DO UPDATE SET priority=excluded.priority
		WHERE excluded.priority>jobs.priority AND jobs.status IN ('queued','retry','blocked')`,
		kind, id, revision, version, priority, now.Unix(), now.Unix(), status)
	return err
}

func (s *Service) matches(p *library.Photo) bool {
	full, err := s.lib.Resolve(p.Path)
	if err != nil {
		return false
	}
	fi, err := os.Stat(full)
	return err == nil && fi.Mode().IsRegular() && fi.Size() == p.Size && fi.ModTime().Equal(p.ModTime)
}

func boolInt(v bool) int {
	if v {
		return 1
	}
	return 0
}
