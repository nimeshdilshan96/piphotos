package processing

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"errors"
	"image/color"
	"image/jpeg"
	"io"
	"math/bits"
	"os"
	"strconv"
	"strings"
	"time"

	"piphotos/internal/library"
)

func (s *Service) execute(ctx context.Context, j *work) result {
	if !s.matches(&j.p) {
		s.lib.Trigger()
		return result{status: "deferred", code: "source_changed"}
	}
	switch j.kind {
	case "preview":
		if s.preview.Ready(&j.p) {
			return result{}
		}
		if ok, err := s.preview.Generate(ctx, &j.p); err != nil {
			if s.preview.Busy != nil && s.preview.Busy() {
				return result{status: "deferred", code: "foreground_preview"}
			}
			return result{status: "retry", code: "preview_error"}
		} else if !ok {
			return result{status: "deferred", code: "preview_unavailable"}
		}
		return result{}
	case "places":
		var lat, lon float64
		if err := s.db.read.QueryRowContext(ctx, `
			SELECT latitude,longitude FROM locations WHERE photo=? AND revision=? AND gps_state='valid'`,
			j.photo, j.revision).Scan(&lat, &lon); err != nil {
			return result{status: "retry", code: "location_read"}
		}
		p := s.places.resolve(lat, lon)
		return result{apply: func(ctx context.Context, tx *sql.Tx) error {
			var id any
			if p.id != "" {
				if _, err := tx.ExecContext(ctx, "INSERT OR IGNORE INTO places VALUES(?,?,?,?,?,?,?)", j.version, p.id, p.country, p.label, p.lat, p.lon, strings.TrimPrefix(p.method, "coastal_")); err != nil {
					return err
				}
				id = p.id
			}
			_, err := tx.ExecContext(ctx, "UPDATE locations SET dataset_version=?,place=?,resolution=? WHERE photo=? AND revision=?", j.version, id, p.method, j.photo, j.revision)
			return err
		}}
	case "tags":
		if !s.preview.Ready(&j.p) {
			ok, err := s.preview.Generate(ctx, &j.p)
			if err != nil && s.preview.Busy != nil && s.preview.Busy() {
				return result{status: "deferred", code: "foreground_preview"}
			}
			if err != nil || !ok {
				return result{status: "retry", code: "tag_preview_error"}
			}
		}
		tags, err := s.tagger.suggest(ctx, s.preview.Path(&j.p))
		if err != nil {
			if errors.Is(err, errTagConfig) {
				return result{status: "blocked", code: "tag_provider_unavailable"}
			}
			return result{status: "retry", code: "tag_provider_error"}
		}
		return result{apply: func(ctx context.Context, tx *sql.Tx) error {
			for _, tag := range tags {
				if _, err := tx.ExecContext(ctx, `
					INSERT INTO annotations(photo,revision,origin,model,vocabulary,value,confidence)
					SELECT ?,?,'suggestion',?,?,?,?
					WHERE NOT EXISTS (
						SELECT 1 FROM annotations
						WHERE photo=? AND revision=? AND value=? AND decision='rejected'
					)
					ON CONFLICT DO NOTHING`,
					j.photo, j.revision, j.version, vocabularyVersion, tag.value, tag.confidence,
					j.photo, j.revision, tag.value); err != nil {
					return err
				}
			}
			return nil
		}}
	case "duplicates":
		return s.duplicate(ctx, j)
	case "faces":
		return s.runFacesJob(ctx, j)
	default:
		return result{status: "failed", code: "unknown_job"}
	}
}

func (s *Service) duplicate(ctx context.Context, j *work) result {
	var digest []byte
	var perceptual, method string
	if j.version == "exact-1" {
		full, err := s.lib.Resolve(j.p.Path)
		if err != nil {
			return result{status: "retry", code: "fingerprint_open"}
		}
		digest, err = hashOriginal(ctx, full, &j.p)
		if err != nil {
			return result{status: "retry", code: "fingerprint_read"}
		}
		method = "exact"
	} else {
		ok := s.preview.Ready(&j.p)
		if !ok && s.cfg.Previews {
			var err error
			ok, err = s.preview.Generate(ctx, &j.p)
			if err != nil && s.preview.Busy != nil && s.preview.Busy() {
				return result{status: "deferred", code: "foreground_preview"}
			}
		}
		if !ok {
			return result{status: "deferred", code: "fingerprint_preview_missing"}
		}
		hash, err := imageHash(s.preview.Path(&j.p))
		if err != nil {
			return result{status: "retry", code: "fingerprint_preview"}
		}
		perceptual = strconv.FormatUint(hash, 16)
		method = "similar"
	}
	return result{apply: func(ctx context.Context, tx *sql.Tx) error {
		_, err := tx.ExecContext(ctx, `
			INSERT INTO fingerprints(photo,revision,version,digest,perceptual) VALUES (?,?,?,?,NULLIF(?,''))
			ON CONFLICT DO NOTHING`, j.photo, j.revision, j.version, digest, perceptual)
		if err != nil {
			return err
		}
		if method == "exact" {
			reconnected, err := s.reconnectRename(ctx, tx, j, digest)
			if err != nil || reconnected {
				return err
			}
			_, err = tx.ExecContext(ctx, `
				INSERT OR IGNORE INTO duplicates
				SELECT min(p.id,?),
				       CASE WHEN p.id<? THEN p.revision ELSE ? END,
				       max(p.id,?),
				       CASE WHEN p.id>? THEN p.revision ELSE ? END,
				       'exact'
				FROM fingerprints f JOIN photos p ON p.id=f.photo AND p.revision=f.revision
				WHERE f.version=? AND f.digest=? AND p.id<>? AND p.size=? AND p.missing_at IS NULL`,
				j.photo, j.photo, j.revision, j.photo, j.photo, j.revision, j.version, digest, j.photo, j.p.Size)
			return err
		}
		return s.similar(ctx, tx, j, perceptual)
	}}
}

func (s *Service) similar(ctx context.Context, tx *sql.Tx, j *work, fingerprint string) error {
	// Bound comparisons per item. Exact matching uses the digest index and
	// covers all entries. Similarity is a best-effort suggestion.
	rows, err := tx.QueryContext(ctx, `
		SELECT p.id,p.revision,f.perceptual FROM fingerprints f
		JOIN photos p ON p.id=f.photo AND p.revision=f.revision
		WHERE f.version=? AND p.id<>? AND f.perceptual IS NOT NULL AND p.missing_at IS NULL
		ORDER BY p.id DESC LIMIT 2048`, j.version, j.photo)
	if err != nil {
		return err
	}
	defer rows.Close()
	type candidate struct{ id, revision int64 }
	var candidates []candidate
	current, _ := strconv.ParseUint(fingerprint, 16, 64)
	for rows.Next() {
		var v candidate
		var text string
		if err := rows.Scan(&v.id, &v.revision, &text); err != nil {
			return err
		}
		if hash, err := strconv.ParseUint(text, 16, 64); err == nil && bits.OnesCount64(current^hash) <= 6 {
			candidates = append(candidates, v)
			if len(candidates) >= 32 {
				break
			}
		}
	}
	if err := rows.Err(); err != nil {
		return err
	}
	if err := rows.Close(); err != nil {
		return err
	}
	for _, c := range candidates {
		a, b, ar, br := j.photo, c.id, j.revision, c.revision
		if a > b {
			a, b, ar, br = b, a, br, ar
		}
		if _, err := tx.ExecContext(ctx, "INSERT OR IGNORE INTO duplicates VALUES(?,?,?,?,'similar')", a, ar, b, br); err != nil {
			return err
		}
	}
	return nil
}

func hashOriginal(ctx context.Context, path string, p *library.Photo) ([]byte, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	before, err := f.Stat()
	if err != nil || !before.Mode().IsRegular() || before.Size() != p.Size || !before.ModTime().Equal(p.ModTime) {
		return nil, errors.New("source_changed")
	}
	const max = 8 << 30
	if p.Size > max {
		return nil, errors.New("source_too_large")
	}
	hash := sha256.New()
	buf := make([]byte, 128<<10)
	var read int64
	for read <= p.Size {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		n, err := f.Read(buf)
		read += int64(n)
		hash.Write(buf[:n])
		if err == io.EOF {
			break
		}
		if err != nil {
			return nil, err
		}
	}
	after, err := f.Stat()
	if err != nil || read != p.Size || after.Size() != p.Size || !after.ModTime().Equal(p.ModTime) {
		return nil, errors.New("source_changed")
	}
	return hash.Sum(nil), nil
}

func imageHash(path string) (uint64, error) {
	f, err := os.Open(path)
	if err != nil {
		return 0, err
	}
	defer f.Close()
	cfg, err := jpeg.DecodeConfig(io.LimitReader(f, 2<<20))
	if err != nil || cfg.Width < 2 || cfg.Height < 2 || cfg.Width > 1200 || cfg.Height > 1200 {
		return 0, errors.New("invalid_small_preview")
	}
	if _, err = f.Seek(0, io.SeekStart); err != nil {
		return 0, err
	}
	img, err := jpeg.Decode(io.LimitReader(f, 2<<20))
	if err != nil {
		return 0, err
	}
	gray := func(x, y int) uint8 { return color.GrayModel.Convert(img.At(x, y)).(color.Gray).Y }
	var hash uint64
	for y := 0; y < 8; y++ {
		for x := 0; x < 8; x++ {
			hash <<= 1
			if gray(x*(cfg.Width-1)/8, y*(cfg.Height-1)/7) > gray((x+1)*(cfg.Width-1)/8, y*(cfg.Height-1)/7) {
				hash |= 1
			}
		}
	}
	return hash, nil
}

// A move can retain identity once exactly one missing record has a matching
// digest. Wait for any other same-size candidates to be hashed before an
// identity transfer. Active copies and manually corrected new records keep
// their individual identities.
func (s *Service) reconnectRename(ctx context.Context, tx *sql.Tx, j *work, digest []byte) (bool, error) {
	if j.revision != 1 {
		return false, nil
	}
	var prior, revision int64
	err := tx.QueryRowContext(ctx, `
		SELECT p.id,p.revision FROM photos p
		JOIN fingerprints f ON f.photo=p.id AND p.revision=f.revision
		WHERE p.missing_at>=? AND f.version='exact-1' AND f.digest=? AND p.size=?
		  AND (SELECT count(*) FROM photos m JOIN fingerprints d ON d.photo=m.id AND d.revision=m.revision
		       WHERE m.missing_at IS NOT NULL AND m.size=p.size AND d.version=f.version AND d.digest=f.digest)=1
		  AND NOT EXISTS (SELECT 1 FROM photos a LEFT JOIN fingerprints h
		                   ON h.photo=a.id AND h.revision=a.revision AND h.version=f.version
		                   WHERE a.missing_at IS NULL AND a.id<>? AND a.size=p.size AND (h.digest IS NULL OR h.digest=?))
		  AND NOT EXISTS (SELECT 1 FROM annotations a WHERE a.photo=? AND (a.origin<>'suggestion' OR a.decision IS NOT NULL))
		LIMIT 1`, time.Now().Add(-s.cfg.MissingGrace).Unix(), digest, j.p.Size, j.photo, digest, j.photo).Scan(&prior, &revision)
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	var album string
	var seen int64
	if err := tx.QueryRowContext(ctx, "SELECT album,observed_at FROM photos WHERE id=?", j.photo).Scan(&album, &seen); err != nil {
		return false, err
	}
	if _, err := tx.ExecContext(ctx, "DELETE FROM photos WHERE id=?", j.photo); err != nil {
		return false, err
	}
	if _, err := tx.ExecContext(ctx, `
		UPDATE photos SET path=?,album=?,mtime_ns=?,observed_at=?,missing_at=NULL,
			taken_ns=CASE WHEN time_source='mtime' THEN ? ELSE taken_ns END WHERE id=?`,
		j.p.Path, album, j.p.ModTime.UnixNano(), seen, j.p.ModTime.UnixNano(), prior); err != nil {
		return false, err
	}
	if _, err := tx.ExecContext(ctx, "UPDATE jobs SET status='retry',token=NULL,lease_until=NULL WHERE photo=? AND status='running'", prior); err != nil {
		return false, err
	}
	if s.cfg.Previews && !s.preview.Ready(&j.p) {
		if _, err := tx.ExecContext(ctx, `
			UPDATE jobs SET status='queued',finished_at=NULL,attempts=0,available_at=?
			WHERE photo=? AND revision=? AND type='preview' AND version=?`, time.Now().Unix(), prior, revision, s.previewVersion); err != nil {
			return false, err
		}
	}
	return true, nil
}
