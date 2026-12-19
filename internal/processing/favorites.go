package processing

import (
	"context"
	"database/sql"
	"errors"
	"time"

	"piphotos/internal/library"
)

// FavoritesData exposes only opaque photo IDs so private filesystem paths never
// leave the server.
type FavoritesData struct {
	State  string   `json:"state"`
	Photos []string `json:"photos"`
}

const (
	favoriteOrigin     = "favorite"
	favoriteModel      = "owner"
	favoriteVocabulary = "favorite"
	favoriteValue      = "favorite"
)

// Favorites returns opaque IDs of visible photos favorited by the owner.
func (s *Service) Favorites(ctx context.Context, photos []*library.Photo) (FavoritesData, error) {
	out := FavoritesData{State: "ready", Photos: []string{}}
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
		SELECT p.path, p.size, p.mtime_ns
		FROM annotations a
		JOIN photos p ON p.id=a.photo AND p.revision=a.revision
		WHERE p.missing_at IS NULL
		  AND a.origin='favorite'
		  AND a.value='favorite'
		  AND a.decision='accepted'
		ORDER BY p.path`)
	if err != nil {
		return FavoritesData{}, err
	}
	defer rows.Close()

	for rows.Next() {
		var path string
		var size, mtime int64
		if err := rows.Scan(&path, &size, &mtime); err != nil {
			return FavoritesData{}, err
		}
		p := visible[path]
		if p == nil || p.Size != size || p.ModTime.UnixNano() != mtime {
			continue
		}
		out.Photos = append(out.Photos, p.ID)
	}
	if err := rows.Err(); err != nil {
		return FavoritesData{}, err
	}
	return out, nil
}

// SetFavorite marks or unmarks a photo as favorite in the annotations table.
// Favorites require no schema migration, survive backups and restores, and
// keep photo identity protected from missing-drive expiry.
func (s *Service) SetFavorite(ctx context.Context, p *library.Photo, favorite bool) (bool, error) {
	if !s.sourceAvailable() {
		return false, ErrSourceUnavailable
	}
	ctx, cancel := context.WithTimeout(ctx, 4*time.Second)
	defer cancel()
	err := transaction(ctx, s.db.write, func(tx *sql.Tx) error {
		var id, revision int64
		err := tx.QueryRowContext(ctx, `
			SELECT id, revision FROM photos
			WHERE path=? AND size=? AND mtime_ns=? AND missing_at IS NULL`,
			p.Path, p.Size, p.ModTime.UnixNano()).Scan(&id, &revision)
		if errors.Is(err, sql.ErrNoRows) {
			return ErrPhotoNotIndexed
		}
		if err != nil {
			return err
		}
		if favorite {
			_, err = tx.ExecContext(ctx, `
				INSERT INTO annotations(photo,revision,origin,model,vocabulary,value,confidence,decision)
				VALUES(?,?,?,?,?,?,NULL,'accepted')
				ON CONFLICT(photo,revision,origin,model,value) DO UPDATE SET decision='accepted'`,
				id, revision, favoriteOrigin, favoriteModel, favoriteVocabulary, favoriteValue)
			return err
		}
		_, err = tx.ExecContext(ctx, `
			DELETE FROM annotations
			WHERE photo=? AND revision=? AND origin=? AND model=? AND value=?`,
			id, revision, favoriteOrigin, favoriteModel, favoriteValue)
		return err
	})
	if err != nil {
		return false, err
	}
	return favorite, nil
}
