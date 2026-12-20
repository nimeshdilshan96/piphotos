package library

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"
)

// TrashDir holds soft-deleted originals inside the photos folder so the
// scanner ignores them and restoring is an atomic same-filesystem rename.
const TrashDir = ".trash"

// TrashedPhoto describes one file currently in Trash.
type TrashedPhoto struct {
	ID        string
	Name      string
	Album     string
	Size      int64
	TrashedAt time.Time
}

func (l *Library) trashRoot() string {
	return filepath.Join(l.root, TrashDir)
}

func freeDest(dir, base string) string {
	candidate := filepath.Join(dir, base)
	if _, err := os.Lstat(candidate); errors.Is(err, os.ErrNotExist) {
		return candidate
	}
	ext := filepath.Ext(base)
	stem := strings.TrimSuffix(base, ext)
	for i := 2; i < 10000; i++ {
		c := filepath.Join(dir, fmt.Sprintf("%s-%d%s", stem, i, ext))
		if _, err := os.Lstat(c); errors.Is(err, os.ErrNotExist) {
			return c
		}
	}
	return filepath.Join(dir, fmt.Sprintf("%s-%d%s", stem, time.Now().UnixNano(), ext))
}

func pruneEmptyDirs(dir, stopAt string) {
	stopClean := filepath.Clean(stopAt)
	for {
		clean := filepath.Clean(dir)
		if clean == stopClean || !within(stopClean, clean) {
			return
		}
		if err := os.Remove(clean); err != nil {
			return
		}
		dir = filepath.Dir(clean)
	}
}

// Trash moves an indexed photo into the hidden Trash folder and removes it from
// the in-memory index immediately.
func (l *Library) Trash(id string) error {
	p, err := l.Get(id)
	if err != nil {
		return err
	}
	src, err := l.Resolve(p.Path)
	if err != nil {
		return err
	}
	relDir := filepath.Dir(filepath.FromSlash(p.Path))
	dstDir := l.trashRoot()
	if relDir != "." {
		dstDir = filepath.Join(dstDir, relDir)
	}
	if err := os.MkdirAll(dstDir, 0o755); err != nil {
		return err
	}
	dst := freeDest(dstDir, filepath.Base(src))
	if err := os.Rename(src, dst); err != nil {
		return err
	}
	now := time.Now()
	_ = os.Chtimes(dst, now, now)

	l.mu.Lock()
	byPath := make(map[string]*Photo, len(l.byPath))
	for k, v := range l.byPath {
		if k != p.Path {
			byPath[k] = v
		}
	}
	l.byPath = byPath
	delete(l.byID, p.ID)
	if list, ok := l.albums[p.Album]; ok {
		next := make([]*Photo, 0, len(list))
		for _, q := range list {
			if q.Path != p.Path {
				next = append(next, q)
			}
		}
		if len(next) == 0 {
			delete(l.albums, p.Album)
		} else {
			l.albums[p.Album] = next
		}
	}
	all := make([]*Photo, 0, len(l.all))
	for _, q := range l.all {
		if q.Path != p.Path {
			all = append(all, q)
		}
	}
	l.all = all
	l.mu.Unlock()

	l.Trigger()
	return nil
}

// TrashList returns photos currently in Trash, newest trashed first.
func (l *Library) TrashList() ([]TrashedPhoto, error) {
	troot := l.trashRoot()
	if _, err := os.Stat(troot); errors.Is(err, os.ErrNotExist) {
		return []TrashedPhoto{}, nil
	} else if err != nil {
		return nil, err
	}
	items := []TrashedPhoto{}
	err := filepath.WalkDir(troot, func(full string, d fs.DirEntry, err error) error {
		if err != nil {
			return nil
		}
		if d.IsDir() {
			return nil
		}
		if d.Type()&os.ModeSymlink != 0 {
			return nil
		}
		name := d.Name()
		if strings.HasPrefix(name, ".") || !AcceptedExt(name) {
			return nil
		}
		info, err := d.Info()
		if err != nil || !info.Mode().IsRegular() {
			return nil
		}
		relOS, err := filepath.Rel(troot, full)
		if err != nil {
			return nil
		}
		rel := filepath.ToSlash(relOS)
		items = append(items, TrashedPhoto{
			ID:        EncodeID(rel),
			Name:      filepath.Base(rel),
			Album:     AlbumOf(rel),
			Size:      info.Size(),
			TrashedAt: info.ModTime(),
		})
		return nil
	})
	if err != nil {
		return nil, err
	}
	sort.Slice(items, func(i, j int) bool {
		if !items[i].TrashedAt.Equal(items[j].TrashedAt) {
			return items[i].TrashedAt.After(items[j].TrashedAt)
		}
		return items[i].Name < items[j].Name
	})
	return items, nil
}

// ResolveTrash validates a trash photo ID and returns its relative and resolved
// filesystem path inside TrashDir.
func (l *Library) ResolveTrash(id string) (rel, full string, err error) {
	rel, err = DecodeID(id)
	if err != nil {
		return "", "", err
	}
	if err := CheckRel(rel); err != nil {
		return "", "", err
	}
	troot := l.trashRoot()
	tresolved, err := filepath.EvalSymlinks(troot)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return "", "", ErrNotFound
		}
		return "", "", err
	}
	candidate := filepath.Join(tresolved, filepath.FromSlash(rel))
	resolved, err := filepath.EvalSymlinks(candidate)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return "", "", ErrNotFound
		}
		return "", "", err
	}
	if !within(tresolved, resolved) {
		return "", "", ErrBadPath
	}
	return rel, resolved, nil
}

// RestoreTrash moves a trashed photo back into the library and re-indexes it.
func (l *Library) RestoreTrash(id string) (*Photo, error) {
	rel, src, err := l.ResolveTrash(id)
	if err != nil {
		return nil, err
	}
	relDir := filepath.Dir(filepath.FromSlash(rel))
	dstDir := l.root
	if relDir != "." {
		dstDir = filepath.Join(dstDir, relDir)
	}
	if err := os.MkdirAll(dstDir, 0o755); err != nil {
		return nil, err
	}
	dst := freeDest(dstDir, filepath.Base(src))
	if err := os.Rename(src, dst); err != nil {
		return nil, err
	}
	pruneEmptyDirs(filepath.Dir(src), l.trashRoot())
	dstRelOS, err := filepath.Rel(l.root, dst)
	if err != nil {
		return nil, err
	}
	dstRel := filepath.ToSlash(dstRelOS)
	return l.Add(dstRel)
}

// PurgeTrash permanently deletes a single file from Trash and returns its
// original relative path.
func (l *Library) PurgeTrash(id string) (string, error) {
	rel, full, err := l.ResolveTrash(id)
	if err != nil {
		return "", err
	}
	if err := os.Remove(full); err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return "", ErrNotFound
		}
		return "", err
	}
	pruneEmptyDirs(filepath.Dir(full), l.trashRoot())
	return rel, nil
}

// EmptyTrash permanently deletes every photo currently in Trash and returns
// their original relative paths.
func (l *Library) EmptyTrash() ([]string, error) {
	items, err := l.TrashList()
	if err != nil {
		return nil, err
	}
	deleted := []string{}
	for _, it := range items {
		rel, err := l.PurgeTrash(it.ID)
		if err == nil {
			deleted = append(deleted, rel)
		} else if !errors.Is(err, ErrNotFound) {
			return deleted, err
		}
	}
	return deleted, nil
}
