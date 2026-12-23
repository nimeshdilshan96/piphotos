package processing

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"time"
)

type JobCount struct {
	Type   string `json:"type"`
	Status string `json:"status"`
	Count  int    `json:"count"`
}

type RunSummary struct {
	Date      string `json:"date"`
	Completed int    `json:"completed"`
	Failed    int    `json:"failed"`
}

type MirrorStatus struct {
	Status           string     `json:"status"`
	StartedAt        *time.Time `json:"startedAt,omitempty"`
	CompletedAt      *time.Time `json:"completedAt,omitempty"`
	FilesTransferred int        `json:"filesTransferred,omitempty"`
	BytesTransferred uint64     `json:"bytesTransferred,omitempty"`
	DurationSec      int        `json:"durationSec,omitempty"`
	Error            string     `json:"error,omitempty"`
}

type BackupDrive struct {
	Name       string        `json:"name"`
	Mounted    bool          `json:"mounted"`
	FreeBytes  uint64        `json:"freeBytes,omitempty"`
	TotalBytes uint64        `json:"totalBytes,omitempty"`
	Mirror     *MirrorStatus `json:"mirror,omitempty"`
}

type Status struct {
	Enabled            bool         `json:"enabled"`
	Degraded           bool         `json:"degraded"`
	Phase              string       `json:"phase"`
	PauseReason        string       `json:"pauseReason,omitempty"`
	LastSuccessfulScan *time.Time   `json:"lastSuccessfulScan,omitempty"`
	WindowStart        *time.Time   `json:"windowStart,omitempty"`
	WindowEnd          *time.Time   `json:"windowEnd,omitempty"`
	OldestPendingAt    *time.Time   `json:"oldestPendingAt,omitempty"`
	BackupAt           *time.Time   `json:"backupAt,omitempty"`
	BackupConfigured   bool         `json:"backupConfigured"`
	ProcessedLastHour  int          `json:"processedLastHour"`
	ActivePhotos       int          `json:"activePhotos"`
	Jobs               []JobCount   `json:"jobs"`
	Storage            []Volume     `json:"storage"`
	BackupDrive        *BackupDrive `json:"backupDrive,omitempty"`
	LastRun            *RunSummary  `json:"lastRun,omitempty"`
	RecentRuns         []RunSummary `json:"recentRuns,omitempty"`
}

func (s *Service) Status(ctx context.Context) Status {
	now := time.Now()
	w := windowAt(now, s.cfg)
	start, end := w.start.UTC(), w.stop.UTC()
	out := Status{Enabled: true, Phase: phaseAt(now, w), WindowStart: &start, WindowEnd: &end, Jobs: []JobCount{}, BackupConfigured: s.cfg.Backup != ""}
	s.mu.Lock()
	out.Degraded = len(s.degraded) > 0
	out.PauseReason = s.pause
	out.Storage = append([]Volume{}, s.storage...)
	if out.Phase == "daytime" && now.Before(s.manualUntil) {
		out.Phase = "manual"
	} else if out.Phase == "daytime" && s.backfillActive {
		out.Phase = "backfill"
	}
	s.mu.Unlock()
	if out.PauseReason != "" {
		out.Phase = "paused"
	}
	if out.BackupConfigured {
		if fi, err := os.Stat(filepath.Join(s.cfg.Backup, backupFilename)); err == nil {
			stamp := fi.ModTime().UTC()
			out.BackupAt = &stamp
		}
	}
	if s.cfg.BackupMount != "" {
		bd := &BackupDrive{
			Name:    filepath.Base(filepath.Clean(s.cfg.BackupMount)),
			Mounted: isMountPoint(s.cfg.BackupMount),
		}
		if bd.Mounted {
			if v, err := volume(bd.Name, s.cfg.BackupMount); err == nil {
				bd.FreeBytes = v.FreeBytes
				bd.TotalBytes = v.TotalBytes
			}
		}
		bd.Mirror = readMirrorStatus(s.cfg.State)
		out.BackupDrive = bd
	}
	ctx, cancel := context.WithTimeout(ctx, 750*time.Millisecond)
	defer cancel()
	if err := s.readStatus(ctx, now, &out); err != nil {
		out.Degraded = true
		if out.PauseReason == "" {
			out.Phase, out.PauseReason = "paused", "index-unavailable"
		}
	}
	return out
}

func (s *Service) readStatus(ctx context.Context, now time.Time, out *Status) error {
	var last, oldest sql.NullInt64
	if err := s.db.read.QueryRowContext(ctx, `
		SELECT (SELECT count(*) FROM photos WHERE missing_at IS NULL),
		       (SELECT CAST(value AS INTEGER) FROM settings WHERE key='last_scan')`).Scan(&out.ActivePhotos, &last); err != nil {
		return err
	}
	out.LastSuccessfulScan = dbTime(last)
	// Restrict progress to configured processor versions and active
	// source revisions. Superseded jobs remain available for diagnosis.
	placesVersion, tagVersion, faceVersion, previewVersion := "no-dataset", "no-model", "no-model", ""
	if s.places != nil {
		placesVersion = s.places.version
	}
	if s.tagger != nil {
		tagVersion = s.tagger.version
	}
	if s.faces != nil {
		faceVersion = s.faces.version
	}
	if s.cfg.Previews {
		previewVersion = s.previewVersion
	}
	filter := `
		FROM jobs j JOIN photos p ON p.id=j.photo AND p.revision=j.revision AND p.missing_at IS NULL
		WHERE ((j.type='places' AND j.version=?) OR (j.type='tags' AND j.version=?) OR
		       (j.type='faces' AND j.version=?) OR (j.type='preview' AND j.version=?) OR j.type='duplicates')`
	args := []any{placesVersion, tagVersion, faceVersion, previewVersion}
	query := fmt.Sprintf("SELECT j.type,j.status,count(*),min(j.enqueued_at) %s GROUP BY j.type,j.status ORDER BY j.type,j.status", filter)
	rows, err := s.db.read.QueryContext(ctx, query, args...)
	if err != nil {
		return err
	}
	for rows.Next() {
		var j JobCount
		var enqueued int64
		if err := rows.Scan(&j.Type, &j.Status, &j.Count, &enqueued); err != nil {
			rows.Close()
			return err
		}
		out.Jobs = append(out.Jobs, j)
		if j.Status != "completed" && j.Status != "failed" && (!oldest.Valid || enqueued < oldest.Int64) {
			oldest = sql.NullInt64{Int64: enqueued, Valid: true}
		}
	}
	err = rows.Err()
	rows.Close()
	if err != nil {
		return err
	}
	out.OldestPendingAt = dbTime(oldest)
	if err := s.db.read.QueryRowContext(ctx, "SELECT count(*) FROM jobs WHERE status='completed' AND finished_at>=?", now.Add(-time.Hour).Unix()).Scan(&out.ProcessedLastHour); err != nil {
		return err
	}
	runRows, err := s.db.read.QueryContext(ctx, "SELECT date,completed,failed FROM runs WHERE maintenance_at IS NOT NULL ORDER BY date DESC LIMIT 7")
	if err != nil {
		return err
	}
	defer runRows.Close()
	for runRows.Next() {
		var r RunSummary
		if err := runRows.Scan(&r.Date, &r.Completed, &r.Failed); err != nil {
			return err
		}
		out.RecentRuns = append(out.RecentRuns, r)
	}
	if err := runRows.Err(); err != nil {
		return err
	}
	if len(out.RecentRuns) > 0 {
		first := out.RecentRuns[0]
		out.LastRun = &first
	}
	return nil
}

func readMirrorStatus(stateDir string) *MirrorStatus {
	if stateDir == "" {
		return nil
	}
	f, err := os.Open(filepath.Join(stateDir, "mirror-status.json"))
	if err != nil {
		return nil
	}
	defer f.Close()
	data, err := io.ReadAll(io.LimitReader(f, 16<<10))
	if err != nil {
		return nil
	}
	var m MirrorStatus
	if err := json.Unmarshal(data, &m); err != nil || m.Status == "" {
		return nil
	}
	return &m
}

func dbTime(n sql.NullInt64) *time.Time {
	if !n.Valid {
		return nil
	}
	t := time.Unix(n.Int64, 0).UTC()
	return &t
}
