// Package thumbs generates JPEG thumbnails on demand and caches them on disk.
//
// Cache files live at <dir>/<size>/<sha1 of relative path>.jpg. Each one
// starts with a JPEG comment segment holding the original's stamp (size and
// mtime), so a changed original is detected by reading a few bytes.
package thumbs

import (
	"bufio"
	"bytes"
	"context"
	"crypto/sha1"
	"encoding/hex"
	"errors"
	"fmt"
	"image"
	"image/color"
	"image/draw"
	"image/jpeg"
	"io"
	"log"
	"os"
	"path/filepath"
	"runtime/debug"
	"strings"
	"sync"
	"time"

	"github.com/gen2brain/h265/heic"

	// Registered with image.Decode for the PNG, GIF and WebP paths.
	_ "image/gif"
	_ "image/png"

	_ "golang.org/x/image/webp"

	"piphotos/internal/library"
)

// Size names a thumbnail size.
type Size string

const (
	Small Size = "small"
	Large Size = "large"
)

// Small is sized by its short edge because grid tiles are square crops:
// the short edge spans the whole tile. 400 px covers a ~200 px tile on a 2×
// screen and a phone's 3-column grid at 3×. The long edge is capped so
// panoramas stay small.
const (
	smallShort = 400
	smallLong  = 1200
	largeLong  = 1600
)

// Fit returns the thumbnail dimensions for a w×h image. It never upscales.
func (s Size) Fit(w, h int) (int, int) {
	if s == Large {
		return fitLong(w, h, largeLong)
	}
	short := min(w, h)
	if short > smallShort {
		w, h = max(1, (w*smallShort+short/2)/short), max(1, (h*smallShort+short/2)/short)
	}
	return fitLong(w, h, smallLong)
}

func (s Size) quality() int {
	if s == Small {
		return 85 // small files anyway; artefacts show on crisp screens
	}
	return 80
}

// cacheVersion is part of every stamp. Bump it whenever thumbnails change
// (size, filter, quality) so cached files and browser caches are refreshed.
const cacheVersion = "4"

// Stamp identifies the current thumbnails of p: the original's size and
// mtime plus the cache version. URLs carry it as ?v= so they can be cached
// forever.
func Stamp(p *library.Photo) string { return cacheVersion + "-" + p.Stamp() }

func PreviewStamp(p *library.Photo, size Size) string {
	if size == Large && p.Format == library.HEIC {
		return cacheVersion + "-gainmap-" + p.Stamp()
	}
	return Stamp(p)
}

// minEmbeddedShort is the smallest short edge of a HEIC's embedded
// thumbnail worth using for Small. iPhones embed 320×240, which is below
// it, so in practice HEIC grid thumbnails come from a full decode.
var minEmbeddedShort = smallShort

// Placeholder is a 1×1 transparent GIF served while a thumbnail is pending.
var Placeholder = []byte{
	0x47, 0x49, 0x46, 0x38, 0x39, 0x61, 0x01, 0x00, 0x01, 0x00, 0x80, 0x00,
	0x00, 0x00, 0x00, 0x00, 0x00, 0x00, 0x00, 0x21, 0xf9, 0x04, 0x01, 0x00,
	0x00, 0x00, 0x00, 0x2c, 0x00, 0x00, 0x00, 0x00, 0x01, 0x00, 0x01, 0x00,
	0x00, 0x02, 0x02, 0x44, 0x01, 0x00, 0x3b,
}

// Resolver maps a photo to the absolute path of its original.
type Resolver func(*library.Photo) (string, error)

type job struct {
	photo *library.Photo
	size  Size
}

func (j job) key() string { return string(j.size) + "/" + j.photo.Path }

// Service owns the cache folder and a bounded pool of decode workers.
type Service struct {
	dir     string
	resolve Resolver
	workers int
	logf    func(string, ...any)

	mu            sync.Mutex
	cond          *sync.Cond
	high          []job           // on-demand requests
	low           []job           // background pre-generation
	inflight      map[string]bool // true while a decode is running
	foreground    int             // number of running high-priority requests
	mediaRequests int
	quietUntil    time.Time
	waiters       map[string][]chan struct{} // job key -> closed when the job finishes
	known         map[string]string          // cache file -> stamp it was verified to hold
	closed        bool
}

// New creates the cache folders. Call Start to run the workers.
func New(dir string, workers int, resolve Resolver) (*Service, error) {
	if workers < 1 {
		workers = 1
	}
	for _, s := range []Size{Small, Large} {
		d := filepath.Join(dir, string(s))
		if err := os.MkdirAll(d, 0o755); err != nil {
			return nil, err
		}
		// Temp files left behind by a power cut.
		if tmps, _ := filepath.Glob(filepath.Join(d, ".tmp-*")); len(tmps) > 0 {
			for _, t := range tmps {
				os.Remove(t)
			}
		}
	}
	s := &Service{
		dir:      dir,
		resolve:  resolve,
		workers:  workers,
		logf:     log.Printf,
		inflight: map[string]bool{},
		waiters:  map[string][]chan struct{}{},
		known:    map[string]string{},
	}
	s.cond = sync.NewCond(&s.mu)
	return s, nil
}

// SetLogger replaces the log function.
func (s *Service) SetLogger(f func(string, ...any)) { s.logf = f }

// Start runs the worker pool until ctx is cancelled.
func (s *Service) Start(ctx context.Context) {
	for i := 0; i < s.workers; i++ {
		go s.worker()
	}
	go func() {
		<-ctx.Done()
		s.mu.Lock()
		s.closed = true
		s.cond.Broadcast()
		s.mu.Unlock()
	}()
}

// Path is where the cached thumbnail for p lives.
func (s *Service) Path(p *library.Photo, size Size) string {
	sum := sha1.Sum([]byte(p.Path))
	return filepath.Join(s.dir, string(size), hex.EncodeToString(sum[:])+".jpg")
}

// Lookup reports where a thumbnail is and whether it is current. When it is
// not current but an older one exists, stale is true and path names it.
func (s *Service) Lookup(p *library.Photo, size Size) (path string, ready, stale bool) {
	path = s.Path(p, size)
	want := PreviewStamp(p, size)

	s.mu.Lock()
	got, ok := s.known[path]
	s.mu.Unlock()
	if ok && got == want {
		return path, true, false
	}

	got, err := readStamp(path)
	if err != nil {
		return path, false, false
	}
	if got == want {
		s.mu.Lock()
		s.known[path] = got
		s.mu.Unlock()
		return path, true, false
	}
	return path, false, true
}

// Ready reports whether a current thumbnail is cached.
func (s *Service) Ready(p *library.Photo, size Size) bool {
	_, ready, _ := s.Lookup(p, size)
	return ready
}

// Request queues p for generation ahead of background work. It returns
// immediately.
func (s *Service) Request(p *library.Photo, size Size) {
	s.enqueue(job{p, size}, true)
}

// Wait queues p like Request and blocks until the thumbnail is ready, the
// job fails, or ctx ends. It reports whether a current thumbnail exists.
func (s *Service) Wait(ctx context.Context, p *library.Photo, size Size) bool {
	if s.Ready(p, size) {
		return true
	}
	key := job{p, size}.key()
	ch := make(chan struct{})
	s.mu.Lock()
	s.waiters[key] = append(s.waiters[key], ch)
	s.mu.Unlock()
	defer s.unsubscribe(key, ch)

	s.Request(p, size)
	// It may have finished between the first check and subscribing.
	if s.Ready(p, size) {
		return true
	}
	select {
	case <-ch:
	case <-ctx.Done():
	}
	return s.Ready(p, size)
}

func (s *Service) unsubscribe(key string, ch chan struct{}) {
	s.mu.Lock()
	defer s.mu.Unlock()
	list := s.waiters[key]
	for i, c := range list {
		if c == ch {
			s.waiters[key] = append(list[:i], list[i+1:]...)
			break
		}
	}
	if len(s.waiters[key]) == 0 {
		delete(s.waiters, key)
	}
}

// Pregen queues small thumbnails for every photo that lacks one, behind any
// on-demand requests.
func (s *Service) Pregen(photos []*library.Photo) {
	var missing []job
	for _, p := range photos {
		if !s.Ready(p, Small) {
			missing = append(missing, job{p, Small})
		}
	}
	if len(missing) == 0 {
		return
	}
	s.mu.Lock()
	// Replace rather than append: the newest scan supersedes older lists.
	s.low = s.low[:0]
	for _, j := range missing {
		if !s.inflight[j.key()] {
			s.low = append(s.low, j)
		}
	}
	s.cond.Broadcast()
	s.mu.Unlock()
	s.logf("thumbs: %d small thumbnails queued for background generation", len(missing))
}

func (s *Service) enqueue(j job, high bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.inflight[j.key()] {
		return
	}
	for _, q := range s.high {
		if q.key() == j.key() {
			return
		}
	}
	if high {
		s.high = append(s.high, j)
	} else {
		s.low = append(s.low, j)
	}
	s.cond.Signal()
}

// Pending is the number of queued jobs (for logs and tests).
func (s *Service) Pending() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return len(s.high) + len(s.low) + len(s.inflight)
}

func (s *Service) next() (job, bool, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for {
		if s.closed {
			return job{}, false, false
		}
		var j job
		high := len(s.high) > 0
		switch {
		case len(s.high) > 0:
			// Newest request first: the user is looking at it now.
			j = s.high[len(s.high)-1]
			s.high = s.high[:len(s.high)-1]
		case len(s.low) > 0:
			j = s.low[0]
			s.low = s.low[1:]
		default:
			s.cond.Wait()
			continue
		}
		if s.inflight[j.key()] {
			continue
		}
		s.inflight[j.key()] = true
		if high {
			s.foreground++
		}
		return j, high, true
	}
}

func (s *Service) worker() {
	for {
		j, high, ok := s.next()
		if !ok {
			return
		}
		if !s.Ready(j.photo, j.size) {
			start := time.Now()
			if err := s.Generate(j.photo, j.size); err != nil {
				s.logf("thumbs: %s generation failed", j.size)
			} else {
				s.logf("thumbs: %s generated in %v", j.size, time.Since(start).Round(time.Millisecond))
			}
		}
		s.mu.Lock()
		if high {
			s.foreground--
		}
		delete(s.inflight, j.key())
		for _, ch := range s.waiters[j.key()] {
			close(ch)
		}
		delete(s.waiters, j.key())
		s.mu.Unlock()
	}
}

// Generate decodes the original and writes the requested thumbnail
// synchronously. A Large request also writes Small, since it is nearly free
// once the image is decoded. A file that cannot be decoded gets a neutral
// grey thumbnail so clients stop waiting for it; it is regenerated if the
// original changes.
func (s *Service) Generate(p *library.Photo, size Size) error {
	img, err := s.decode(p, size)
	if err != nil {
		grey := image.NewRGBA(image.Rect(0, 0, 400, 300))
		draw.Draw(grey, grey.Bounds(), &image.Uniform{color.RGBA{0x55, 0x55, 0x55, 0xff}}, image.Point{}, draw.Src)
		if werr := s.write(p, size, grey, srgbICC); werr != nil {
			return errors.Join(err, werr)
		}
		return err
	}
	defer debug.FreeOSMemory() // hand the decoded image back to the OS on a 1 GB Pi

	var icc []byte
	if path, err := s.resolve(p); err == nil {
		icc = readICC(path, p.Format)
	}

	if size == Large {
		large := Scale(img, Large)
		icc = toSRGB(large, icc)
		img = nil
		var small image.Image
		if !s.Ready(p, Small) {
			small = Scale(large, Small)
		}
		if p.Format == library.HEIC {
			if path, err := s.resolve(p); err == nil {
				appleGainMapPreview(path, large)
			}
		}
		if err := s.write(p, Large, large, icc); err != nil {
			return err
		}
		if small != nil {
			return s.write(p, Small, small, icc)
		}
		return nil
	}
	small := Scale(img, Small)
	return s.write(p, Small, small, toSRGB(small, icc))
}

// RenderSmallJPEG decodes an arbitrary image file (including HEIC) and returns
// an upright small JPEG preview in memory without touching the thumbnail cache.
func (s *Service) RenderSmallJPEG(path string) ([]byte, error) {
	format, ok, err := library.SniffFile(path)
	if err != nil {
		return nil, err
	}
	if !ok {
		return nil, errors.New("unsupported image format")
	}
	img, err := decodeFile(path, format, Small)
	if err != nil {
		return nil, err
	}
	small := Scale(img, Small)
	var buf bytes.Buffer
	if err := jpeg.Encode(&buf, small, &jpeg.Options{Quality: Small.quality()}); err != nil {
		return nil, err
	}
	return buf.Bytes(), nil
}

// decode returns an upright image of the original. For a small HEIC it uses
// the embedded thumbnail when there is one, avoiding a full decode.
func (s *Service) decode(p *library.Photo, size Size) (image.Image, error) {
	path, err := s.resolve(p)
	if err != nil {
		return nil, err
	}
	return decodeFile(path, p.Format, size)
}

func decodeFile(path string, format library.Format, size Size) (image.Image, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()

	switch format {
	case library.HEIC:
		// The decoder applies irot/imir itself with AutoRotate; EXIF
		// orientation must not be applied on top of it.
		opts := heic.Options{AutoRotate: true}
		if size == Small {
			if t, err := heic.DecodeThumbnail(bufio.NewReader(f), opts); err == nil {
				if b := t.Bounds(); min(b.Dx(), b.Dy()) >= minEmbeddedShort {
					return t, nil
				}
			}
			if _, err := f.Seek(0, io.SeekStart); err != nil {
				return nil, err
			}
		}
		return heic.Decode(bufio.NewReader(f), opts)
	case library.JPEG:
		img, err := jpeg.Decode(bufio.NewReader(f))
		if err != nil {
			return nil, err
		}
		if _, err := f.Seek(0, io.SeekStart); err != nil {
			return nil, err
		}
		if o := library.JPEGOrientation(bufio.NewReader(f)); o != 1 {
			return orientedImage{img, o}, nil
		}
		return img, nil
	default:
		img, _, err := image.Decode(bufio.NewReader(f))
		return img, err
	}
}

// orientedImage carries an EXIF orientation that Resize applies after
// scaling, which is much cheaper than rotating the full-size original.
type orientedImage struct {
	image.Image
	orientation int
}

// write encodes img as JPEG with the stamp comment and atomically replaces
// the cache file.
func (s *Service) write(p *library.Photo, size Size, img image.Image, icc []byte) error {
	path := s.Path(p, size)
	var buf bytes.Buffer
	if err := jpeg.Encode(&buf, img, &jpeg.Options{Quality: size.quality()}); err != nil {
		return err
	}
	stamp := PreviewStamp(p, size)
	data := withICC(withComment(buf.Bytes(), stampPrefix+stamp), icc)

	tmp, err := os.CreateTemp(filepath.Dir(path), ".tmp-*")
	if err != nil {
		return err
	}
	defer os.Remove(tmp.Name()) // no-op after a successful rename
	if _, err := tmp.Write(data); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Sync(); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := os.Rename(tmp.Name(), path); err != nil {
		return err
	}
	s.known[path] = stamp
	return nil
}

const stampPrefix = "piphotos:"

// withComment inserts a COM segment right after the SOI marker.
func withComment(jpg []byte, comment string) []byte {
	out := make([]byte, 0, len(jpg)+len(comment)+4)
	out = append(out, jpg[:2]...)
	n := len(comment) + 2
	out = append(out, 0xFF, 0xFE, byte(n>>8), byte(n))
	out = append(out, comment...)
	return append(out, jpg[2:]...)
}

// readStamp reads the stamp comment from the start of a cache file.
func readStamp(path string) (string, error) {
	f, err := os.Open(path)
	if err != nil {
		return "", err
	}
	defer f.Close()
	head := make([]byte, 6+len(stampPrefix)+64)
	n, _ := io.ReadFull(f, head)
	head = head[:n]
	if n < 6 || head[0] != 0xFF || head[1] != 0xD8 || head[2] != 0xFF || head[3] != 0xFE {
		return "", fmt.Errorf("%s: no stamp", path)
	}
	l := int(head[4])<<8 | int(head[5])
	if l < 2 || 4+l > n {
		return "", fmt.Errorf("%s: bad stamp", path)
	}
	c := string(head[6 : 4+l])
	if !strings.HasPrefix(c, stampPrefix) {
		return "", fmt.Errorf("%s: bad stamp", path)
	}
	// A file truncated by a power cut must not count as valid.
	fi, err := f.Stat()
	if err != nil || fi.Size() < int64(4+l+100) {
		return "", fmt.Errorf("%s: truncated", path)
	}
	return strings.TrimPrefix(c, stampPrefix), nil
}
