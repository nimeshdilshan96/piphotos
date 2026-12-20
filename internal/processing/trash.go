package processing

import (
	"context"
	"database/sql"
	"time"
)

// MarkTrashed marks photos moved into Trash as missing immediately so they
// disappear from DB-backed views (favorites, tags, map, people) while keeping
// their metadata and edits intact in case the owner restores them.
func (s *Service) MarkTrashed(ctx context.Context, paths []string) error {
	if len(paths) == 0 {
		return nil
	}
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	now := time.Now().Unix()
	return transaction(ctx, s.db.write, func(tx *sql.Tx) error {
		for _, p := range paths {
			if _, err := tx.ExecContext(ctx,
				`UPDATE photos SET missing_at=? WHERE path=? AND missing_at IS NULL`,
				now, p); err != nil {
				return err
			}
		}
		return nil
	})
}

// DeletePhotos permanently removes photo records (cascading metadata, places,
// duplicates, annotations, jobs, faces, and face_rejections), removes
// observations, cleans up empty people rows, and refreshes cover faces.
func (s *Service) DeletePhotos(ctx context.Context, paths []string) error {
	if len(paths) == 0 {
		return nil
	}
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	return transaction(ctx, s.db.write, func(tx *sql.Tx) error {
		for _, p := range paths {
			if _, err := tx.ExecContext(ctx, `DELETE FROM photos WHERE path=?`, p); err != nil {
				return err
			}
			if _, err := tx.ExecContext(ctx, `DELETE FROM observations WHERE path=?`, p); err != nil {
				return err
			}
		}
		if _, err := tx.ExecContext(ctx, `
			DELETE FROM people
			WHERE NOT EXISTS (SELECT 1 FROM faces f WHERE f.person=people.id AND f.status<>'excluded')`); err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, `
			UPDATE people
			SET cover_face = (
				SELECT f.id FROM faces f
				WHERE f.person=people.id AND f.status<>'excluded'
				ORDER BY f.quality DESC, f.id ASC LIMIT 1
			)
			WHERE NOT EXISTS (
				SELECT 1 FROM faces f
				WHERE f.id=people.cover_face AND f.person=people.id AND f.status<>'excluded'
			)`); err != nil {
			return err
		}
		return nil
	})
}
