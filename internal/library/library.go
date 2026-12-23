// Package library scans the photos folder and keeps an in-memory index of
// every photo in it, grouped into albums.
package library

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"log"
	"os"
	"path"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"
)

// UnsortedAlbum holds files that sit directly in the photos folder.
const UnsortedAlbum = "Unsorted"

// UploadsAlbum is the top-level folder uploads are written into.
const UploadsAlbum = "Uploads"

// ErrNotFound is returned when an id does not name an indexed photo.
var ErrNotFound = errors.New("photo not found")

// Photo is one indexed image. Values are never modified after creation, so
// they can be shared between goroutines freely.
type Photo struct {
	ID       string
	Path     string // slash-separated, relative to the photos folder
	Name     string
	Album    string
	Size     int64
	ModTime  time.Time
	Taken    time.Time // EXIF date taken, or ModTime
	Width    int
	Height   int
	Format   Format
	Metadata Metadata `json:"-"`
}

// Stamp changes whenever the original's size or mtime changes. Thumbnail
// cache entries and URLs are keyed on it.
func (p *Photo) Stamp() string {
	return fmt.Sprintf("%d-%d", p.Size, p.ModTime.UnixNano())
}

// Album summarises one album.
type Album struct {
	Name  string
	Count int
	Cover string // photo id of the newest photo
}

// Library is the index of the photos folder.
type Library struct {
	root    string
	exclude []string // absolute folders to skip, e.g. a cache inside root
	logf    func(format string, args ...any)

	scanMu sync.Mutex // one scan at a time
	mu     sync.RWMutex
	byPath map[string]*Photo
	byID   map[string]*Photo
	albums map[string][]*Photo // newest first; slices are replaced, never mutated
	all    []*Photo

	trigger       chan struct{}
	onScan        []func([]*Photo)
	onSnapshot    func([]*Photo, bool)
	onAdd         func(*Photo)
	restore       func(string, int64, time.Time) *Photo
	sourceReady   func() bool
	rescanAllowed func() bool
}

// New opens a library rooted at dir, creating the folder if needed. Folders
// listed in exclude are skipped while scanning.
func New(dir string, exclude ...string) (*Library, error) {
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return nil, err
	}
	root, err := filepath.Abs(dir)
	if err != nil {
		return nil, err
	}
	if root, err = filepath.EvalSymlinks(root); err != nil {
		return nil, err
	}
	l := &Library{
		root:    root,
		logf:    log.Printf,
		byPath:  map[string]*Photo{},
		byID:    map[string]*Photo{},
		albums:  map[string][]*Photo{},
		trigger: make(chan struct{}, 1),
	}
	for _, e := range exclude {
		if a, err := filepath.Abs(e); err == nil {
			if r, err := filepath.EvalSymlinks(a); err == nil {
				a = r
			}
			l.exclude = append(l.exclude, a)
		}
	}
	return l, nil
}

// Root is the absolute, symlink-resolved photos folder.
func (l *Library) Root() string { return l.root }

// SetLogger replaces the log function (tests silence it).
func (l *Library) SetLogger(f func(string, ...any)) { l.logf = f }

// SetRescanAllowed installs a predicate consulted before each periodic ticker
// rescan. When it returns false, the ticker skips walking disk so external
// drives can stay spun down. Explicit Trigger calls always run. Call before Run.
func (l *Library) SetRescanAllowed(f func() bool) { l.rescanAllowed = f }

// OnScan registers a callback run after every completed scan with the full
// list of photos. Register before starting Run.
func (l *Library) OnScan(f func([]*Photo)) { l.onScan = append(l.onScan, f) }

// Observe connects the optional durable index. Call before starting scans.
func (l *Library) Observe(snapshot func([]*Photo, bool), add func(*Photo), restore func(string, int64, time.Time) *Photo, sourceReady func() bool) {
	l.onSnapshot, l.onAdd, l.restore, l.sourceReady = snapshot, add, restore, sourceReady
}

// Resolve maps a relative path to an absolute one, following symlinks, and
// fails if the result is outside the photos folder.
func (l *Library) Resolve(rel string) (string, error) {
	if err := CheckRel(rel); err != nil {
		return "", err
	}
	full := filepath.Join(l.root, filepath.FromSlash(rel))
	resolved, err := filepath.EvalSymlinks(full)
	if err != nil {
		return "", err
	}
	if !within(l.root, resolved) {
		return "", ErrBadPath
	}
	return resolved, nil
}

func within(root, p string) bool {
	r, err := filepath.Rel(root, p)
	if err != nil {
		return false
	}
	return r != ".." && !strings.HasPrefix(r, ".."+string(filepath.Separator)) && !filepath.IsAbs(r)
}

// AlbumOf returns the album a relative path belongs to.
func AlbumOf(rel string) string {
	if i := strings.IndexByte(rel, '/'); i > 0 {
		return rel[:i]
	}
	return UnsortedAlbum
}

// Scan walks the photos folder and replaces the index. Files whose size and
// mtime are unchanged since the last scan are not re-read.
func (l *Library) Scan() error {
	l.scanMu.Lock()
	defer l.scanMu.Unlock()

	l.mu.RLock()
	prev := l.byPath
	l.mu.RUnlock()

	if l.sourceReady != nil && !l.sourceReady() {
		l.onSnapshot(l.All(), false)
		return errors.New("source unavailable")
	}
	source, sourceErr := os.Stat(l.root)
	complete := sourceErr == nil
	next := make(map[string]*Photo, len(prev))
	err := filepath.WalkDir(l.root, func(full string, d fs.DirEntry, err error) error {
		if err != nil {
			complete = false
			// An unreadable subfolder should not abort the whole scan.
			l.logf("scan: %v", err)
			if d != nil && d.IsDir() && full != l.root {
				return fs.SkipDir
			}
			return nil
		}
		name := d.Name()
		if d.IsDir() {
			if full == l.root {
				return nil
			}
			if strings.HasPrefix(name, ".") || strings.HasPrefix(name, "@") || l.excluded(full) {
				return fs.SkipDir
			}
			return nil
		}
		if strings.HasPrefix(name, ".") || !AcceptedExt(name) {
			return nil
		}
		relOS, err := filepath.Rel(l.root, full)
		if err != nil {
			return nil
		}
		rel := filepath.ToSlash(relOS)
		p, err := l.index(rel, prev[rel])
		if err != nil {
			if !errors.Is(err, errUnsupported) && !errors.Is(err, ErrBadPath) {
				complete = false
				l.logf("scan: %s: %v", rel, err)
			}
			return nil
		}
		next[rel] = p
		return nil
	})
	if err != nil {
		return err
	}
	current, err := os.Stat(l.root)
	if err != nil || sourceErr != nil || !os.SameFile(source, current) || (l.sourceReady != nil && !l.sourceReady()) {
		if l.onSnapshot != nil {
			l.onSnapshot(l.All(), false)
		}
		return nil
	}
	if !complete {
		for path, photo := range prev {
			if _, found := next[path]; !found {
				next[path] = photo
			}
		}
	}
	l.replace(next)

	all := l.All()
	if l.onSnapshot != nil {
		l.onSnapshot(all, complete)
	}
	for _, f := range l.onScan {
		f(all)
	}
	return nil
}

func (l *Library) excluded(full string) bool {
	for _, e := range l.exclude {
		if full == e {
			return true
		}
	}
	return false
}

// index builds the Photo for rel, reusing prev when the file is unchanged.
func (l *Library) index(rel string, prev *Photo) (*Photo, error) {
	full, err := l.Resolve(rel)
	if err != nil {
		return nil, err
	}
	fi, err := os.Stat(full)
	if err != nil {
		return nil, err
	}
	if !fi.Mode().IsRegular() {
		return nil, errUnsupported
	}
	if prev != nil && prev.Size == fi.Size() && prev.ModTime.Equal(fi.ModTime()) {
		return prev, nil
	}
	if prev == nil && l.restore != nil {
		if restored := l.restore(rel, fi.Size(), fi.ModTime()); restored != nil {
			return restored, nil
		}
	}
	m, err := readMeta(full)
	if err != nil {
		return nil, err
	}
	after, err := os.Stat(full)
	if err != nil || !os.SameFile(fi, after) || fi.Size() != after.Size() || !fi.ModTime().Equal(after.ModTime()) {
		return nil, errors.New("source changed during indexing")
	}
	taken := m.taken
	if taken.IsZero() {
		taken = fi.ModTime()
	}
	return &Photo{
		ID:       EncodeID(rel),
		Path:     rel,
		Name:     path.Base(rel),
		Album:    AlbumOf(rel),
		Size:     fi.Size(),
		ModTime:  fi.ModTime(),
		Taken:    taken,
		Width:    m.width,
		Height:   m.height,
		Format:   m.format,
		Metadata: m.details,
	}, nil
}

// replace swaps in a new index, rebuilding the album lists.
func (l *Library) replace(byPath map[string]*Photo) {
	byID := make(map[string]*Photo, len(byPath))
	albums := map[string][]*Photo{}
	all := make([]*Photo, 0, len(byPath))
	for _, p := range byPath {
		byID[p.ID] = p
		albums[p.Album] = append(albums[p.Album], p)
		all = append(all, p)
	}
	for _, list := range albums {
		sortNewest(list)
	}
	sortNewest(all)

	l.mu.Lock()
	l.byPath, l.byID, l.albums, l.all = byPath, byID, albums, all
	l.mu.Unlock()
}

func sortNewest(list []*Photo) {
	sort.Slice(list, func(i, j int) bool {
		a, b := list[i], list[j]
		if !a.Taken.Equal(b.Taken) {
			return a.Taken.After(b.Taken)
		}
		return a.Path < b.Path
	})
}

// Add indexes a single file immediately, e.g. right after an upload, so it
// shows up without waiting for the next scan.
func (l *Library) Add(rel string) (*Photo, error) {
	// Wait for any running scan, which would otherwise replace the index
	// with a snapshot taken before this file existed.
	l.scanMu.Lock()
	defer l.scanMu.Unlock()
	p, err := l.index(rel, nil)
	if err != nil {
		return nil, err
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	if old, ok := l.byPath[rel]; ok {
		delete(l.byID, old.ID)
	}
	byPath := make(map[string]*Photo, len(l.byPath)+1)
	for k, v := range l.byPath {
		byPath[k] = v
	}
	byPath[rel] = p
	l.byPath = byPath
	l.byID[p.ID] = p
	l.albums[p.Album] = insertNewest(l.albums[p.Album], p)
	l.all = insertNewest(l.all, p)
	if l.onAdd != nil {
		l.onAdd(p)
	}
	return p, nil
}

// insertNewest returns a new slice with p in sorted position, replacing any
// entry with the same path.
func insertNewest(list []*Photo, p *Photo) []*Photo {
	out := make([]*Photo, 0, len(list)+1)
	for _, q := range list {
		if q.Path != p.Path {
			out = append(out, q)
		}
	}
	out = append(out, p)
	sortNewest(out)
	return out
}

// Get looks up a photo by id.
func (l *Library) Get(id string) (*Photo, error) {
	if _, err := DecodeID(id); err != nil {
		return nil, err
	}
	l.mu.RLock()
	p, ok := l.byID[id]
	l.mu.RUnlock()
	if !ok {
		return nil, ErrNotFound
	}
	return p, nil
}

// PhotoByPath returns the indexed photo for a slash-separated relative path.
func (l *Library) PhotoByPath(rel string) (*Photo, bool) {
	l.mu.RLock()
	defer l.mu.RUnlock()
	p, ok := l.byPath[rel]
	return p, ok
}

// Albums lists albums sorted by name, with Unsorted last.
func (l *Library) Albums() []Album {
	l.mu.RLock()
	defer l.mu.RUnlock()
	out := make([]Album, 0, len(l.albums))
	for name, list := range l.albums {
		if len(list) == 0 {
			continue
		}
		out = append(out, Album{Name: name, Count: len(list), Cover: list[0].ID})
	}
	sort.Slice(out, func(i, j int) bool {
		a, b := out[i].Name, out[j].Name
		if (a == UnsortedAlbum) != (b == UnsortedAlbum) {
			return b == UnsortedAlbum
		}
		return strings.ToLower(a) < strings.ToLower(b)
	})
	return out
}

// Photos returns an album's photos, newest first. The slice must not be
// modified.
func (l *Library) Photos(album string) ([]*Photo, bool) {
	l.mu.RLock()
	defer l.mu.RUnlock()
	list, ok := l.albums[album]
	return list, ok
}

// All returns every photo, newest first. The slice must not be modified.
func (l *Library) All() []*Photo {
	l.mu.RLock()
	defer l.mu.RUnlock()
	return l.all
}

// Trigger asks Run for a rescan soon, without blocking.
func (l *Library) Trigger() {
	select {
	case l.trigger <- struct{}{}:
	default:
	}
}

// Run rescans every interval and whenever Trigger is called, until ctx ends.
func (l *Library) Run(ctx context.Context, interval time.Duration) {
	t := time.NewTicker(interval)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
			if l.rescanAllowed != nil && !l.rescanAllowed() {
				continue
			}
		case <-l.trigger:
		}
		start := time.Now()
		if err := l.Scan(); err != nil {
			l.logf("rescan failed: %v", err)
			continue
		}
		l.logf("rescan: %d photos in %v", len(l.All()), time.Since(start).Round(time.Millisecond))
	}
}
