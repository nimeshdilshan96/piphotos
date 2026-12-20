// Package storage provides a read-only tree scanner and directory lister for
// visualizing disk usage and folder structure on the configured drive root.
package storage

import (
	"errors"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"

	"golang.org/x/sys/unix"
)

const (
	maxDepth      = 16
	cacheTTL      = 30 * time.Second
	defaultLimit  = 200
	maxLimit      = 500
	allAlbumKey   = "_all"
)

var (
	ErrBadPath    = errors.New("invalid path")
	ErrNotFound   = errors.New("path not found")
	ErrPermission = errors.New("permission denied")
)

// DiskInfo summarizes filesystem capacity for the storage root.
type DiskInfo struct {
	TotalBytes uint64 `json:"totalBytes"`
	UsedBytes  uint64 `json:"usedBytes"`
	FreeBytes  uint64 `json:"freeBytes"`
}

// DirNode summarizes a directory and its descendant folders.
type DirNode struct {
	Name        string     `json:"name"`
	Path        string     `json:"path"`
	Size        int64      `json:"size"`
	DirectSize  int64      `json:"directSize"`
	Files       int        `json:"files"`
	DirectFiles int        `json:"directFiles"`
	Dirs        int        `json:"dirs"`
	Unreadable  bool       `json:"unreadable,omitempty"`
	AlbumKey    string     `json:"albumKey,omitempty"`
	Children    []*DirNode `json:"children,omitempty"`
}

// Tree is the cached snapshot of the storage root.
type Tree struct {
	RootName  string    `json:"rootName"`
	Disk      DiskInfo  `json:"disk"`
	Root      *DirNode  `json:"root"`
	ScannedAt time.Time `json:"scannedAt"`
}

// Entry represents a single direct child (folder or file) inside a directory.
type Entry struct {
	Name       string    `json:"name"`
	Path       string    `json:"path"`
	IsDir      bool      `json:"isDir"`
	Size       int64     `json:"size"`
	ModTime    time.Time `json:"modTime"`
	Unreadable bool      `json:"unreadable,omitempty"`
	PhotoID    string    `json:"photoId,omitempty"`
	Thumb      string    `json:"thumb,omitempty"`
}

// DirListing holds the direct children of one directory.
type DirListing struct {
	Path       string  `json:"path"`
	AlbumKey   string  `json:"albumKey,omitempty"`
	TotalFiles int     `json:"totalFiles"`
	Truncated  bool    `json:"truncated,omitempty"`
	Entries    []Entry `json:"entries"`
}

// Scanner walks a resolved storage root directory read-only.
type Scanner struct {
	root      string
	photosDir string

	mu     sync.Mutex
	cached *Tree
}

// New creates a Scanner rooted at root. photosDir, when non-empty, enables
// album key tagging and photo thumbnail lookup for items inside the library.
func New(root, photosDir string) (*Scanner, error) {
	absRoot, err := filepath.Abs(root)
	if err != nil {
		return nil, err
	}
	resolvedRoot, err := filepath.EvalSymlinks(absRoot)
	if err != nil {
		return nil, err
	}
	fi, err := os.Stat(resolvedRoot)
	if err != nil {
		return nil, err
	}
	if !fi.IsDir() {
		return nil, errors.New("storage root is not a directory")
	}

	var resolvedPhotos string
	if photosDir != "" {
		if a, err := filepath.Abs(photosDir); err == nil {
			if r, err := filepath.EvalSymlinks(a); err == nil {
				resolvedPhotos = r
			}
		}
	}

	return &Scanner{
		root:      resolvedRoot,
		photosDir: resolvedPhotos,
	}, nil
}

// Root returns the resolved storage root path.
func (s *Scanner) Root() string { return s.root }

// Tree returns the directory tree snapshot, reusing a cached copy for up to 30 s
// unless force is true.
func (s *Scanner) Tree(force bool) (*Tree, error) {
	s.mu.Lock()
	if !force && s.cached != nil && time.Since(s.cached.ScannedAt) < cacheTTL {
		t := s.cached
		s.mu.Unlock()
		return t, nil
	}
	s.mu.Unlock()

	disk, _ := readDisk(s.root)
	rootName := filepath.Base(s.root)
	if rootName == string(filepath.Separator) || rootName == "." {
		rootName = s.root
	}
	rootNode := s.walkDir(s.root, "", rootName, 0)
	t := &Tree{
		RootName:  rootName,
		Disk:      disk,
		Root:      rootNode,
		ScannedAt: time.Now().UTC(),
	}

	s.mu.Lock()
	s.cached = t
	s.mu.Unlock()
	return t, nil
}

func readDisk(p string) (DiskInfo, error) {
	var st unix.Statfs_t
	if err := unix.Statfs(p, &st); err != nil {
		return DiskInfo{}, err
	}
	bsize := uint64(st.Bsize)
	total := uint64(st.Blocks) * bsize
	free := uint64(st.Bavail) * bsize
	var used uint64
	if total >= free {
		used = total - free
	}
	return DiskInfo{
		TotalBytes: total,
		UsedBytes:  used,
		FreeBytes:  free,
	}, nil
}

func (s *Scanner) walkDir(abs, rel, name string, depth int) *DirNode {
	node := &DirNode{
		Name:     name,
		Path:     rel,
		AlbumKey: s.albumKey(abs),
	}
	entries, err := os.ReadDir(abs)
	if err != nil {
		if errors.Is(err, os.ErrPermission) {
			node.Unreadable = true
		}
		return node
	}

	for _, e := range entries {
		t := e.Type()
		if t&os.ModeSymlink != 0 {
			continue
		}
		eName := e.Name()
		childAbs := filepath.Join(abs, eName)
		childRel := eName
		if rel != "" {
			childRel = rel + "/" + eName
		}
		if e.IsDir() {
			node.Dirs++
			if depth < maxDepth {
				child := s.walkDir(childAbs, childRel, eName, depth+1)
				node.Size += child.Size
				node.Files += child.Files
				node.Dirs += child.Dirs
				node.Children = append(node.Children, child)
			}
			continue
		}
		info, err := e.Info()
		if err != nil || !info.Mode().IsRegular() {
			continue
		}
		sz := info.Size()
		node.DirectSize += sz
		node.DirectFiles++
		node.Size += sz
		node.Files++
	}

	sort.Slice(node.Children, func(i, j int) bool {
		a, b := node.Children[i], node.Children[j]
		if a.Size != b.Size {
			return a.Size > b.Size
		}
		return strings.ToLower(a.Name) < strings.ToLower(b.Name)
	})
	return node
}

// albumKey maps directories inside photosDir to PiPhotos album keys.
func (s *Scanner) albumKey(abs string) string {
	if s.photosDir == "" {
		return ""
	}
	if abs == s.photosDir {
		return allAlbumKey
	}
	rel, err := filepath.Rel(s.photosDir, abs)
	if err != nil || rel == "." || strings.HasPrefix(rel, "..") || filepath.IsAbs(rel) {
		return ""
	}
	slash := filepath.ToSlash(rel)
	parts := strings.Split(slash, "/")
	for _, p := range parts {
		if strings.HasPrefix(p, ".") || strings.HasPrefix(p, "@") {
			return ""
		}
	}
	if len(parts) == 1 {
		return parts[0]
	}
	return ""
}

// ListDir returns the direct children of rel under the storage root.
// Directories are sorted by name ascending; regular files are sorted by size
// descending and capped at limit (default 200, max 500).
func (s *Scanner) ListDir(rel string, limit int, photoLookup func(relToPhotos string) (string, bool)) (*DirListing, error) {
	if limit <= 0 {
		limit = defaultLimit
	}
	if limit > maxLimit {
		limit = maxLimit
	}
	clean, abs, err := s.resolve(rel)
	if err != nil {
		return nil, err
	}
	entries, err := os.ReadDir(abs)
	if err != nil {
		if errors.Is(err, os.ErrPermission) {
			return nil, ErrPermission
		}
		if errors.Is(err, os.ErrNotExist) {
			return nil, ErrNotFound
		}
		return nil, err
	}

	var dirs []Entry
	var files []Entry
	for _, e := range entries {
		if e.Type()&os.ModeSymlink != 0 {
			continue
		}
		eName := e.Name()
		childAbs := filepath.Join(abs, eName)
		childRel := eName
		if clean != "" {
			childRel = clean + "/" + eName
		}
		info, err := e.Info()
		var modTime time.Time
		if err == nil {
			modTime = info.ModTime().UTC()
		}
		if e.IsDir() {
			dirs = append(dirs, Entry{
				Name:       eName,
				Path:       childRel,
				IsDir:      true,
				ModTime:    modTime,
				Unreadable: isDirUnreadable(childAbs),
			})
			continue
		}
		if err != nil || !info.Mode().IsRegular() {
			continue
		}
		ent := Entry{
			Name:    eName,
			Path:    childRel,
			Size:    info.Size(),
			ModTime: modTime,
		}
		if photoLookup != nil && s.photosDir != "" {
			if pRel, ok := s.relToPhotos(childAbs); ok {
				if id, found := photoLookup(pRel); found {
					ent.PhotoID = id
					ent.Thumb = "/api/photos/" + id + "/thumb"
				}
			}
		}
		files = append(files, ent)
	}

	sort.Slice(dirs, func(i, j int) bool {
		return strings.ToLower(dirs[i].Name) < strings.ToLower(dirs[j].Name)
	})
	sort.Slice(files, func(i, j int) bool {
		if files[i].Size != files[j].Size {
			return files[i].Size > files[j].Size
		}
		return strings.ToLower(files[i].Name) < strings.ToLower(files[j].Name)
	})

	totalFiles := len(files)
	truncated := false
	if totalFiles > limit {
		files = files[:limit]
		truncated = true
	}

	out := make([]Entry, 0, len(dirs)+len(files))
	out = append(out, dirs...)
	out = append(out, files...)
	return &DirListing{
		Path:       clean,
		AlbumKey:   s.albumKey(abs),
		TotalFiles: totalFiles,
		Truncated:  truncated,
		Entries:    out,
	}, nil
}

func (s *Scanner) relToPhotos(abs string) (string, bool) {
	rel, err := filepath.Rel(s.photosDir, abs)
	if err != nil || rel == "." || strings.HasPrefix(rel, "..") || filepath.IsAbs(rel) {
		return "", false
	}
	slash := filepath.ToSlash(rel)
	for _, seg := range strings.Split(slash, "/") {
		if strings.HasPrefix(seg, ".") || strings.HasPrefix(seg, "@") {
			return "", false
		}
	}
	return slash, true
}

func (s *Scanner) resolve(rel string) (string, string, error) {
	if rel == "" {
		return "", s.root, nil
	}
	if strings.ContainsRune(rel, 0) || strings.ContainsRune(rel, '\\') || strings.HasPrefix(rel, "/") {
		return "", "", ErrBadPath
	}
	for _, seg := range strings.Split(rel, "/") {
		if seg == "" || seg == "." || seg == ".." {
			return "", "", ErrBadPath
		}
	}
	cleaned := path.Clean(rel)
	if cleaned == "." || cleaned == ".." || strings.HasPrefix(cleaned, "../") {
		return "", "", ErrBadPath
	}
	full := filepath.Join(s.root, filepath.FromSlash(cleaned))
	resolved, err := filepath.EvalSymlinks(full)
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return "", "", ErrNotFound
		}
		if errors.Is(err, fs.ErrPermission) {
			return "", "", ErrPermission
		}
		return "", "", ErrBadPath
	}
	if !within(s.root, resolved) {
		return "", "", ErrBadPath
	}
	fi, err := os.Stat(resolved)
	if err != nil {
		if errors.Is(err, fs.ErrPermission) {
			return "", "", ErrPermission
		}
		return "", "", ErrNotFound
	}
	if !fi.IsDir() {
		return "", "", ErrBadPath
	}
	return cleaned, resolved, nil
}

func within(root, p string) bool {
	r, err := filepath.Rel(root, p)
	if err != nil {
		return false
	}
	return r != ".." && !strings.HasPrefix(r, ".."+string(filepath.Separator)) && !filepath.IsAbs(r)
}

func isDirUnreadable(abs string) bool {
	f, err := os.Open(abs)
	if err != nil {
		return errors.Is(err, os.ErrPermission)
	}
	_ = f.Close()
	return false
}
