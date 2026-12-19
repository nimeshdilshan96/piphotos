package processing

import (
	"context"
	"database/sql"
	"errors"
	"math"
	"sort"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"piphotos/internal/library"
)

// TagSummary aggregates photos sharing an effective tag without exposing
// private paths, GPS coordinates, or internal database identifiers.
type TagSummary struct {
	Value  string   `json:"value"`
	Count  int      `json:"count"`
	Photos []string `json:"photos"`
}

type TagsData struct {
	State string       `json:"state"`
	Tags  []TagSummary `json:"tags"`
}

type PhotoTag struct {
	Value      string   `json:"value"`
	Origin     string   `json:"origin"`
	Decision   string   `json:"decision"`
	Confidence *float64 `json:"confidence,omitempty"`
}

type TagAction struct {
	Action   string `json:"action"`
	Value    string `json:"value"`
	NewValue string `json:"newValue,omitempty"`
}

var (
	ErrInvalidTag        = errors.New("invalid_tag")
	ErrInvalidTagAction  = errors.New("invalid_tag_action")
	ErrTagNotFound       = errors.New("tag_not_found")
	ErrPhotoNotIndexed   = errors.New("photo_not_indexed")
	ErrSourceUnavailable = errors.New("source_unavailable")
)

func normalizeTag(raw string) (string, error) {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return "", ErrInvalidTag
	}
	var b strings.Builder
	b.Grow(len(trimmed))
	inSpace := false
	for _, r := range trimmed {
		if unicode.IsSpace(r) {
			if !inSpace {
				b.WriteByte(' ')
				inSpace = true
			}
			continue
		}
		inSpace = false
		lr := unicode.ToLower(r)
		if !(unicode.IsLetter(lr) || unicode.IsDigit(lr) || lr == '-' || lr == '_') {
			return "", ErrInvalidTag
		}
		b.WriteRune(lr)
	}
	out := b.String()
	n := utf8.RuneCountInString(out)
	if n < 1 || n > 64 {
		return "", ErrInvalidTag
	}
	return out, nil
}

type annotationRow struct {
	origin     string
	model      string
	value      string
	confidence sql.NullFloat64
	decision   sql.NullString
}

func roundConfidence(v float64) *float64 {
	r := math.Round(v*1000) / 1000
	return &r
}

func (s *Service) activeTagModel() string {
	if s.tagger != nil {
		return s.tagger.version
	}
	return ""
}

func resolveEffectiveTags(rows []annotationRow, activeModel string, minConfidence float64) []PhotoTag {
	type bucket struct {
		hasManual      bool
		hasRejected    bool
		hasAccepted    bool
		acceptedConf   float64
		hasAcceptedVal bool
		hasPending     bool
		pendingConf    float64
		hasPendingVal  bool
	}
	grouped := make(map[string]*bucket)
	for _, row := range rows {
		b := grouped[row.value]
		if b == nil {
			b = &bucket{}
			grouped[row.value] = b
		}
		switch {
		case row.origin == "manual":
			b.hasManual = true
		case row.decision.Valid && row.decision.String == "rejected":
			b.hasRejected = true
		case row.decision.Valid && row.decision.String == "accepted":
			b.hasAccepted = true
			if row.confidence.Valid && (!b.hasAcceptedVal || row.confidence.Float64 > b.acceptedConf) {
				b.acceptedConf = row.confidence.Float64
				b.hasAcceptedVal = true
			}
		case row.origin == "suggestion" && !row.decision.Valid:
			if activeModel != "" && row.model != activeModel {
				continue
			}
			b.hasPending = true
			if row.confidence.Valid && (!b.hasPendingVal || row.confidence.Float64 > b.pendingConf) {
				b.pendingConf = row.confidence.Float64
				b.hasPendingVal = true
			}
		}
	}
	out := make([]PhotoTag, 0, len(grouped))
	for value, b := range grouped {
		switch {
		case b.hasManual:
			out = append(out, PhotoTag{Value: value, Origin: "manual", Decision: "accepted"})
		case b.hasRejected:
			continue
		case b.hasAccepted:
			tag := PhotoTag{Value: value, Origin: "suggestion", Decision: "accepted"}
			if b.hasAcceptedVal {
				tag.Confidence = roundConfidence(b.acceptedConf)
			}
			out = append(out, tag)
		case b.hasPending && b.hasPendingVal && b.pendingConf >= minConfidence:
			out = append(out, PhotoTag{
				Value:      value,
				Origin:     "suggestion",
				Decision:   "pending",
				Confidence: roundConfidence(b.pendingConf),
			})
		}
	}
	sort.Slice(out, func(i, j int) bool {
		ia := out[i].Decision == "accepted"
		ja := out[j].Decision == "accepted"
		if ia != ja {
			return ia
		}
		return out[i].Value < out[j].Value
	})
	return out
}

func (s *Service) Tags(ctx context.Context, photos []*library.Photo) (TagsData, error) {
	out := TagsData{State: "ready", Tags: []TagSummary{}}
	if !s.sourceAvailable() {
		out.State = "unavailable"
		return out, nil
	}
	visible := make(map[string]*library.Photo, len(photos))
	for _, p := range photos {
		visible[p.Path] = p
	}
	ctx, cancel := context.WithTimeout(ctx, 4*time.Second)
	defer cancel()
	rows, err := s.db.read.QueryContext(ctx, `
		SELECT p.path,p.size,p.mtime_ns,a.origin,a.model,a.value,a.confidence,a.decision
		FROM annotations a
		JOIN photos p ON p.id=a.photo AND p.revision=a.revision
		WHERE p.missing_at IS NULL AND a.origin<>'favorite'
		ORDER BY p.path,a.value`)
	if err != nil {
		return TagsData{}, err
	}
	defer rows.Close()

	perPhoto := make(map[string][]annotationRow)
	for rows.Next() {
		var path string
		var size, mtime int64
		var a annotationRow
		if err := rows.Scan(&path, &size, &mtime, &a.origin, &a.model, &a.value, &a.confidence, &a.decision); err != nil {
			return TagsData{}, err
		}
		p := visible[path]
		if p == nil || p.Size != size || p.ModTime.UnixNano() != mtime {
			continue
		}
		perPhoto[p.ID] = append(perPhoto[p.ID], a)
	}
	if err := rows.Err(); err != nil {
		return TagsData{}, err
	}

	activeModel := s.activeTagModel()
	byTag := make(map[string][]string)
	for _, p := range photos {
		list := perPhoto[p.ID]
		if len(list) == 0 {
			continue
		}
		for _, tag := range resolveEffectiveTags(list, activeModel, s.cfg.TagMinConfidence) {
			byTag[tag.Value] = append(byTag[tag.Value], p.ID)
		}
	}
	out.Tags = make([]TagSummary, 0, len(byTag))
	for value, ids := range byTag {
		out.Tags = append(out.Tags, TagSummary{
			Value:  value,
			Count:  len(ids),
			Photos: ids,
		})
	}
	sort.Slice(out.Tags, func(i, j int) bool {
		if out.Tags[i].Count != out.Tags[j].Count {
			return out.Tags[i].Count > out.Tags[j].Count
		}
		return out.Tags[i].Value < out.Tags[j].Value
	})
	return out, nil
}

func (s *Service) PhotoTags(ctx context.Context, p *library.Photo) ([]PhotoTag, error) {
	if !s.sourceAvailable() {
		return nil, ErrSourceUnavailable
	}
	ctx, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	var id, revision int64
	err := s.db.read.QueryRowContext(ctx, `
		SELECT id,revision FROM photos
		WHERE path=? AND size=? AND mtime_ns=? AND missing_at IS NULL`,
		p.Path, p.Size, p.ModTime.UnixNano()).Scan(&id, &revision)
	if errors.Is(err, sql.ErrNoRows) {
		return []PhotoTag{}, nil
	}
	if err != nil {
		return nil, err
	}
	return s.readPhotoTags(ctx, id, revision)
}

func (s *Service) readPhotoTags(ctx context.Context, id, revision int64) ([]PhotoTag, error) {
	rows, err := s.db.read.QueryContext(ctx, `
		SELECT origin,model,value,confidence,decision
		FROM annotations
		WHERE photo=? AND revision=? AND origin<>'favorite'`, id, revision)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var list []annotationRow
	for rows.Next() {
		var a annotationRow
		if err := rows.Scan(&a.origin, &a.model, &a.value, &a.confidence, &a.decision); err != nil {
			return nil, err
		}
		list = append(list, a)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	return resolveEffectiveTags(list, s.activeTagModel(), s.cfg.TagMinConfidence), nil
}

func (s *Service) UpdatePhotoTag(ctx context.Context, p *library.Photo, req TagAction) ([]PhotoTag, error) {
	if !s.sourceAvailable() {
		return nil, ErrSourceUnavailable
	}
	action := strings.ToLower(strings.TrimSpace(req.Action))
	switch action {
	case "add", "accept", "reject", "rename", "remove":
	default:
		return nil, ErrInvalidTagAction
	}
	value, err := normalizeTag(req.Value)
	if err != nil {
		return nil, err
	}
	var newValue string
	if action == "rename" {
		newValue, err = normalizeTag(req.NewValue)
		if err != nil {
			return nil, err
		}
		if value == newValue {
			return nil, ErrInvalidTagAction
		}
	}

	ctx, cancel := context.WithTimeout(ctx, 4*time.Second)
	defer cancel()
	err = transaction(ctx, s.db.write, func(tx *sql.Tx) error {
		var id, revision int64
		if err := tx.QueryRowContext(ctx, `
			SELECT id,revision FROM photos
			WHERE path=? AND size=? AND mtime_ns=? AND missing_at IS NULL`,
			p.Path, p.Size, p.ModTime.UnixNano()).Scan(&id, &revision); err != nil {
			if errors.Is(err, sql.ErrNoRows) {
				return ErrPhotoNotIndexed
			}
			return err
		}
		switch action {
		case "add":
			if _, err := tx.ExecContext(ctx, `
				DELETE FROM annotations
				WHERE photo=? AND revision=? AND origin='suggestion' AND decision='rejected' AND value=?`,
				id, revision, value); err != nil {
				return err
			}
			_, err := tx.ExecContext(ctx, `
				INSERT INTO annotations(photo,revision,origin,model,vocabulary,value,confidence,decision)
				VALUES(?,?,'manual','user','user',?,NULL,'accepted')
				ON CONFLICT(photo,revision,origin,model,value) DO UPDATE SET decision='accepted'`,
				id, revision, value)
			return err
		case "accept":
			res, err := tx.ExecContext(ctx, `
				UPDATE annotations SET decision='accepted'
				WHERE photo=? AND revision=? AND origin='suggestion' AND value=?`,
				id, revision, value)
			if err != nil {
				return err
			}
			if n, _ := res.RowsAffected(); n == 0 {
				return ErrTagNotFound
			}
			return nil
		case "reject", "remove":
			delRes, err := tx.ExecContext(ctx, `
				DELETE FROM annotations
				WHERE photo=? AND revision=? AND origin='manual' AND value=?`,
				id, revision, value)
			if err != nil {
				return err
			}
			updRes, err := tx.ExecContext(ctx, `
				UPDATE annotations SET decision='rejected'
				WHERE photo=? AND revision=? AND origin='suggestion' AND value=?`,
				id, revision, value)
			if err != nil {
				return err
			}
			delN, _ := delRes.RowsAffected()
			updN, _ := updRes.RowsAffected()
			if delN+updN == 0 {
				return ErrTagNotFound
			}
			return nil
		case "rename":
			var exists int
			if err := tx.QueryRowContext(ctx, `
				SELECT count(*) FROM annotations
				WHERE photo=? AND revision=? AND value=?
				  AND (origin='manual' OR (origin='suggestion' AND (decision IS NULL OR decision='accepted')))`,
				id, revision, value).Scan(&exists); err != nil {
				return err
			}
			if exists == 0 {
				return ErrTagNotFound
			}
			if _, err := tx.ExecContext(ctx, `
				DELETE FROM annotations
				WHERE photo=? AND revision=? AND origin='manual' AND value=?`,
				id, revision, value); err != nil {
				return err
			}
			if _, err := tx.ExecContext(ctx, `
				UPDATE annotations SET decision='rejected'
				WHERE photo=? AND revision=? AND origin='suggestion' AND value=?`,
				id, revision, value); err != nil {
				return err
			}
			if _, err := tx.ExecContext(ctx, `
				DELETE FROM annotations
				WHERE photo=? AND revision=? AND origin='suggestion' AND decision='rejected' AND value=?`,
				id, revision, newValue); err != nil {
				return err
			}
			_, err := tx.ExecContext(ctx, `
				INSERT INTO annotations(photo,revision,origin,model,vocabulary,value,confidence,decision)
				VALUES(?,?,'manual','user','user',?,NULL,'accepted')
				ON CONFLICT(photo,revision,origin,model,value) DO UPDATE SET decision='accepted'`,
				id, revision, newValue)
			return err
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	return s.PhotoTags(ctx, p)
}
