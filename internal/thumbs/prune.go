package thumbs

import (
	"errors"
	"os"
	"path/filepath"

	"piphotos/internal/library"
)

// Expire removes only stamped derivatives of this exact missing revision.
// A newer file at the same path may already have its own previews.
func (s *Service) Expire(p *library.Photo) error {
	for _, size := range []Size{Small, Large} {
		path := s.Path(p, size)
		dir, err := os.Lstat(filepath.Dir(path))
		if errors.Is(err, os.ErrNotExist) {
			continue
		}
		if err != nil {
			return err
		}
		if !dir.IsDir() {
			return errors.New("unsafe cache directory")
		}
		info, err := os.Lstat(path)
		if errors.Is(err, os.ErrNotExist) {
			continue
		}
		if err != nil {
			return err
		}
		if !info.Mode().IsRegular() {
			continue
		}
		stamp, err := readStamp(path)
		if err != nil || stamp != PreviewStamp(p, size) {
			continue
		}
		s.mu.Lock()
		curr, err := os.Lstat(path)
		if err == nil && os.SameFile(info, curr) {
			err = os.Remove(path)
			delete(s.known, path)
		}
		s.mu.Unlock()
		if err != nil && !errors.Is(err, os.ErrNotExist) {
			return err
		}
	}
	return nil
}
