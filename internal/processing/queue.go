package processing

import (
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/hex"
	"errors"
	"time"

	"piphotos/internal/library"
)

const leaseDuration = time.Minute

type work struct {
	id, photo, revision, attempts int64
	kind, version, token          string
	p                             library.Photo
	mtime                         int64
}

func (s *Service) claim(ctx context.Context, now time.Time, overnight bool) (*work, error) {
	kinds := []string{"preview"}
	if overnight {
		kinds = append(kinds, "places", "tags", "duplicates")
		if s.cfg.People && s.faces != nil {
			kinds = append(kinds, "faces")
		}
	}
	for range kinds {
		index := s.nextKind % len(kinds)
		kind := kinds[index]
		s.nextKind++
		switch kind {
		case "preview":
			if !s.cfg.Previews {
				continue
			}
		case "places":
			if s.places == nil {
				continue
			}
		case "tags":
			if s.tagger == nil {
				continue
			}
		case "faces":
			if !s.cfg.People || s.faces == nil {
				continue
			}
		}
		j := &work{kind: kind, token: hex.EncodeToString(randomToken())}
		oldFirst := s.slots%5 == 4
		version := ""
		switch kind {
		case "preview":
			version = s.previewVersion
		case "places":
			version = s.places.version
		case "tags":
			version = s.tagger.version
		case "faces":
			version = s.faces.version
		}
		err := transaction(ctx, s.db.write, func(tx *sql.Tx) error {
			err := tx.QueryRowContext(ctx, `
				SELECT j.id,j.photo,j.revision,j.version,j.attempts,p.path,p.size,p.mtime_ns,p.width,p.height,p.format
				FROM jobs j JOIN photos p ON p.id=j.photo AND p.revision=j.revision AND p.missing_at IS NULL
				WHERE j.type=? AND (?='' OR j.version=?)
				  AND ((j.status IN ('queued','retry') AND j.available_at<=?) OR (j.status='running' AND j.lease_until<=?))
				ORDER BY CASE WHEN ? THEN j.priority ELSE -j.priority END, j.enqueued_at,j.id
				LIMIT 1`, kind, version, version, now.Unix(), now.Unix(), oldFirst).
				Scan(&j.id, &j.photo, &j.revision, &j.version, &j.attempts, &j.p.Path, &j.p.Size, &j.mtime, &j.p.Width, &j.p.Height, &j.p.Format)
			if err != nil {
				return err
			}
			_, err = tx.ExecContext(ctx, `UPDATE jobs SET status='running',token=?,lease_until=?,error_code=NULL WHERE id=?`, j.token, now.Add(leaseDuration).Unix(), j.id)
			return err
		})
		if errors.Is(err, sql.ErrNoRows) {
			continue
		}
		if err != nil {
			return nil, err
		}
		s.slots++
		j.p.ModTime = time.Unix(0, j.mtime)
		return j, nil
	}
	return nil, nil
}

func randomToken() []byte {
	token := make([]byte, 16)
	rand.Read(token)
	return token
}

type result struct {
	apply        func(context.Context, *sql.Tx) error
	status, code string
}

func (s *Service) process(ctx, serviceCtx context.Context, j *work) {
	leaseCtx, cancel := context.WithCancel(ctx)
	done := make(chan struct{})
	go func() {
		defer close(done)
		ticker := time.NewTicker(leaseDuration / 3)
		defer ticker.Stop()
		pressure := time.NewTicker(time.Second)
		defer pressure.Stop()
		for {
			select {
			case <-leaseCtx.Done():
				return
			case <-pressure.C:
				if reason, _ := s.resources(); reason != "" || s.ownerPaused() {
					cancel()
					return
				}
			case <-ticker.C:
				res, err := s.db.write.ExecContext(leaseCtx, `
					UPDATE jobs SET lease_until=? WHERE id=? AND token=? AND status='running' AND lease_until>?
					AND EXISTS(SELECT 1 FROM photos p WHERE p.id=jobs.photo AND p.revision=jobs.revision AND p.missing_at IS NULL)`,
					time.Now().Add(leaseDuration).Unix(), j.id, j.token, time.Now().Unix())
				if err != nil {
					cancel()
					return
				}
				n, _ := res.RowsAffected()
				if n != 1 {
					cancel()
					return
				}
			}
		}
	}()
	r := s.execute(leaseCtx, j)
	if ctx.Err() != nil || leaseCtx.Err() != nil {
		r = result{status: "deferred", code: "interrupted"}
	}
	cancel()
	<-done
	finishCtx, finishCancel := context.WithTimeout(context.WithoutCancel(serviceCtx), time.Second)
	defer finishCancel()
	if r.status == "" && (!s.sourceAvailable() || !s.matches(&j.p)) {
		r = result{status: "deferred", code: "source_changed"}
		s.lib.Trigger()
	}
	s.recordError("commit_job", s.finish(finishCtx, j, time.Now(), r))
}

func (s *Service) finish(ctx context.Context, j *work, now time.Time, r result) error {
	return transaction(ctx, s.db.write, func(tx *sql.Tx) error {
		status := r.status
		attempts := j.attempts
		available := now
		var finished any
		switch status {
		case "":
			status, finished = "completed", now.Unix()
		case "deferred":
			status = "retry"
			available = now.Add(15 * time.Second)
		case "retry":
			attempts++
			delays := []time.Duration{5 * time.Minute, 30 * time.Minute, 2 * time.Hour}
			if j.attempts < int64(len(delays)) {
				available = now.Add(delays[j.attempts])
			} else {
				status, finished = "failed", now.Unix()
			}
		case "failed":
			finished = now.Unix()
		}
		res, err := tx.ExecContext(ctx, `
			UPDATE jobs SET status=?,error_code=NULLIF(?,''),attempts=?,available_at=?,finished_at=?,token=NULL,lease_until=NULL
			WHERE id=? AND token=? AND status='running' AND lease_until>?
			  AND EXISTS(SELECT 1 FROM photos p WHERE p.id=jobs.photo AND p.revision=jobs.revision AND p.missing_at IS NULL)`,
			status, r.code, attempts, available.Unix(), finished, j.id, j.token, now.Unix())
		if err != nil {
			return err
		}
		n, err := res.RowsAffected()
		if err != nil || n != 1 {
			return err
		}
		if r.apply != nil {
			return r.apply(ctx, tx)
		}
		return nil
	})
}
