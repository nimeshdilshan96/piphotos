// Package api serves the JSON API, thumbnails, originals and the web app.
package api

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"io/fs"
	"log"
	"mime"
	"net/http"
	"net/url"
	"os"
	"sync"
	"time"

	"piphotos/internal/library"
	"piphotos/internal/processing"
	"piphotos/internal/thumbs"
)

// thumbWait bounds how long a ?wait=1 thumbnail request is held open.
const thumbWait = 10 * time.Second

// AllAlbum is the album key that lists every photo.
const AllAlbum = "_all"

// Server holds the handler dependencies.
type Server struct {
	Lib       *library.Library
	Thumbs    *thumbs.Service
	MaxUpload int64 // per-file limit in bytes
	// BackupStamp, when set, is a file whose mtime is the time of the last
	// backup (e.g. touched by a nightly rsync). Empty hides the label.
	BackupStamp      string
	ProcessingStatus func(context.Context) processing.Status
	LocationMap      func(context.Context, []*library.Photo) (processing.MapData, error)
	Tags             func(context.Context, []*library.Photo) (processing.TagsData, error)
	PhotoTags        func(context.Context, *library.Photo) ([]processing.PhotoTag, error)
	UpdatePhotoTag   func(context.Context, *library.Photo, processing.TagAction) ([]processing.PhotoTag, error)
	Duplicates       func(context.Context, []*library.Photo) (processing.DuplicatesData, error)
	// Web is the embedded front end, served at /.
	Web fs.FS
	// Now is replaceable in tests; it decides the Uploads/YYYY/MM folder.
	Now func() time.Time

	uploadMu sync.Mutex // serialises choosing a free file name
}

// Handler builds the routes.
func (s *Server) Handler() http.Handler {
	if s.Now == nil {
		s.Now = time.Now
	}
	mux := http.NewServeMux()
	mux.HandleFunc("GET /healthz", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/plain; charset=utf-8")
		w.Write([]byte("ok"))
	})
	mux.HandleFunc("GET /api/status", s.status)
	mux.HandleFunc("GET /api/processing/status", s.processingStatus)
	mux.HandleFunc("GET /api/map", s.locationMap)
	mux.HandleFunc("GET /api/tags", s.tags)
	mux.HandleFunc("GET /api/duplicates", s.duplicates)
	mux.HandleFunc("GET /api/albums", s.albums)
	mux.HandleFunc("GET /api/albums/{album}", s.album)
	mux.HandleFunc("GET /api/photos/{id}/tags", s.photoTags)
	mux.HandleFunc("POST /api/photos/{id}/tags", s.updatePhotoTag)
	mux.HandleFunc("GET /api/photos/{id}/thumb", s.thumb(thumbs.Small))
	mux.HandleFunc("GET /api/photos/{id}/large", s.thumb(thumbs.Large))
	mux.HandleFunc("GET /api/photos/{id}/original", s.original)
	mux.HandleFunc("POST /api/upload", s.upload)
	if s.Web != nil {
		files := http.FileServerFS(s.Web)
		mux.Handle("GET /{$}", noCache(files))
		mux.Handle("GET /app.js", noCache(files))
		mux.Handle("GET /style.css", noCache(files))
	}
	return mux
}

// noCache makes browsers revalidate the app files, so an upgrade is picked up
// on the next load. They are tiny and served with Last-Modified anyway.
func noCache(h http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "no-cache")
		h.ServeHTTP(w, r)
	})
}

type albumJSON struct {
	Key   string `json:"key"`
	Name  string `json:"name"`
	Count int    `json:"count"`
	Cover string `json:"cover,omitempty"`
}

type photoJSON struct {
	ID         string `json:"id"`
	Name       string `json:"name"`
	Album      string `json:"album"`
	Taken      string `json:"taken"` // local wall-clock time, no zone
	Width      int    `json:"width"`
	Height     int    `json:"height"`
	Size       int64  `json:"size"`
	Format     string `json:"format"`
	Thumb      string `json:"thumb"`
	Large      string `json:"large"`
	Original   string `json:"original"`
	ThumbReady bool   `json:"thumbReady"`
}

// wallClock is what the browser parses as local time. EXIF dates carry no
// zone, so the Pi's local zone is the only meaningful one.
const wallClock = "2006-01-02T15:04:05"

func (s *Server) photoJSON(p *library.Photo) photoJSON {
	base := "/api/photos/" + p.ID
	v := "?v=" + url.QueryEscape(thumbs.Stamp(p))
	return photoJSON{
		ID:         p.ID,
		Name:       p.Name,
		Album:      p.Album,
		Taken:      p.Taken.In(time.Local).Format(wallClock),
		Width:      p.Width,
		Height:     p.Height,
		Size:       p.Size,
		Format:     string(p.Format),
		Thumb:      base + "/thumb" + v,
		Large:      base + "/large?v=" + url.QueryEscape(thumbs.PreviewStamp(p, thumbs.Large)),
		Original:   base + "/original",
		ThumbReady: s.Thumbs.Ready(p, thumbs.Small),
	}
}

func (s *Server) processingStatus(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	out := processing.Status{Phase: "disabled", Jobs: []processing.JobCount{}, Storage: []processing.Volume{}}
	if s.ProcessingStatus != nil {
		out = s.ProcessingStatus(r.Context())
	}
	writeJSON(w, http.StatusOK, out)
}

func (s *Server) status(w http.ResponseWriter, r *http.Request) {
	resp := struct {
		Photos     int     `json:"photos"`
		LastBackup *string `json:"lastBackup"`
	}{Photos: len(s.Lib.All())}
	if s.BackupStamp != "" {
		if fi, err := os.Stat(s.BackupStamp); err == nil {
			t := fi.ModTime().In(time.Local).Format(wallClock)
			resp.LastBackup = &t
		}
	}
	writeJSON(w, http.StatusOK, resp)
}

func (s *Server) albums(w http.ResponseWriter, r *http.Request) {
	all := s.Lib.All()
	out := []albumJSON{{Key: AllAlbum, Name: "All photos", Count: len(all)}}
	if len(all) > 0 {
		out[0].Cover = all[0].ID
	}
	for _, a := range s.Lib.Albums() {
		out = append(out, albumJSON{Key: a.Name, Name: a.Name, Count: a.Count, Cover: a.Cover})
	}
	writeJSON(w, http.StatusOK, out)
}

func (s *Server) album(w http.ResponseWriter, r *http.Request) {
	key := r.PathValue("album")
	var list []*library.Photo
	if key == AllAlbum {
		list = s.Lib.All()
	} else {
		var ok bool
		if list, ok = s.Lib.Photos(key); !ok {
			writeError(w, http.StatusNotFound, "album not found")
			return
		}
	}
	photos := make([]photoJSON, len(list))
	for i, p := range list {
		photos[i] = s.photoJSON(p)
	}
	writeJSON(w, http.StatusOK, struct {
		Album  string      `json:"album"`
		Photos []photoJSON `json:"photos"`
	}{key, photos})
}

// photo looks up the {id} path value, writing 400/404 on failure.
func (s *Server) photo(w http.ResponseWriter, r *http.Request) (*library.Photo, bool) {
	p, err := s.Lib.Get(r.PathValue("id"))
	switch {
	case errors.Is(err, library.ErrBadPath):
		writeError(w, http.StatusBadRequest, "invalid photo id")
		return nil, false
	case err != nil:
		writeError(w, http.StatusNotFound, "photo not found")
		return nil, false
	}
	return p, true
}

func (s *Server) thumb(size thumbs.Size) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		p, ok := s.photo(w, r)
		if !ok {
			return
		}
		defer s.Thumbs.BeginMedia()()
		path, ready, stale := s.Thumbs.Lookup(p, size)
		if !ready && r.URL.Query().Get("wait") == "1" {
			// The viewer asks to wait: answer the moment the image exists
			// rather than making it poll. Bounded so a slow decode on a Pi
			// still falls back to the placeholder and a retry.
			ctx, cancel := context.WithTimeout(r.Context(), thumbWait)
			ready = s.Thumbs.Wait(ctx, p, size)
			cancel()
		}
		if !ready {
			// Never block on a decode: queue it and hand back the previous
			// thumbnail, or a transparent pixel, which the client retries.
			s.Thumbs.Request(p, size)
			w.Header().Set("Cache-Control", "no-store")
			w.Header().Set("X-Thumb-Pending", "1")
			if stale && serveFile(w, r, path, "image/jpeg") {
				return
			}
			w.Header().Set("Content-Type", "image/gif")
			w.Write(thumbs.Placeholder)
			return
		}
		if r.URL.Query().Get("v") == thumbs.PreviewStamp(p, size) {
			// The URL changes whenever the original does.
			w.Header().Set("Cache-Control", "public, max-age=31536000, immutable")
		} else {
			w.Header().Set("Cache-Control", "no-cache")
		}
		if !serveFile(w, r, path, "image/jpeg") {
			writeError(w, http.StatusInternalServerError, "thumbnail unavailable")
		}
	}
}

func (s *Server) original(w http.ResponseWriter, r *http.Request) {
	p, ok := s.photo(w, r)
	if !ok {
		return
	}
	defer s.Thumbs.BeginMedia()()
	path, err := s.Lib.Resolve(p.Path)
	if err != nil {
		writeError(w, http.StatusNotFound, "photo not found")
		return
	}
	if r.URL.Query().Get("download") == "1" {
		w.Header().Set("Content-Disposition", mime.FormatMediaType("attachment", map[string]string{"filename": p.Name}))
	}
	w.Header().Set("Cache-Control", "no-cache")
	if !serveFile(w, r, path, p.Format.MIME()) {
		writeError(w, http.StatusNotFound, "photo not found")
	}
}

// serveFile serves a file with Range and conditional request support. It
// returns false, having written nothing, if the file cannot be opened.
func serveFile(w http.ResponseWriter, r *http.Request, path, contentType string) bool {
	f, err := os.Open(path)
	if err != nil {
		return false
	}
	defer f.Close()
	fi, err := f.Stat()
	if err != nil || !fi.Mode().IsRegular() {
		return false
	}
	w.Header().Set("Content-Type", contentType)
	w.Header().Set("X-Content-Type-Options", "nosniff")
	http.ServeContent(w, r, "", fi.ModTime(), f)
	return true
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(status)
	if err := json.NewEncoder(w).Encode(v); err != nil {
		log.Printf("api: encode: %v", err)
	}
}

func writeError(w http.ResponseWriter, status int, msg string) {
	writeJSON(w, status, map[string]string{"error": msg})
}

func (s *Server) locationMap(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	if s.LocationMap == nil {
		writeJSON(w, http.StatusOK, processing.MapData{State: "disabled"})
		return
	}
	q := r.URL.Query()
	key := q.Get("album")
	var list []*library.Photo
	if key == "" || key == AllAlbum {
		list = s.Lib.All()
	} else {
		var ok bool
		list, ok = s.Lib.Photos(key)
		if !ok {
			writeError(w, http.StatusNotFound, "album not found")
			return
		}
	}
	fromStr, toStr := q.Get("from"), q.Get("to")
	var fromTime, toTime time.Time
	var err error
	if fromStr != "" {
		if fromTime, err = time.ParseInLocation("2006-01-02", fromStr, time.Local); err != nil {
			writeError(w, http.StatusBadRequest, "invalid date range")
			return
		}
	}
	if toStr != "" {
		if toTime, err = time.ParseInLocation("2006-01-02", toStr, time.Local); err != nil {
			writeError(w, http.StatusBadRequest, "invalid date range")
			return
		}
	}
	if fromStr != "" && toStr != "" && fromTime.After(toTime) {
		writeError(w, http.StatusBadRequest, "invalid date range")
		return
	}
	if fromStr != "" || toStr != "" {
		filtered := make([]*library.Photo, 0, len(list))
		for _, p := range list {
			if fromStr != "" && p.Taken.Before(fromTime) {
				continue
			}
			if toStr != "" && !p.Taken.Before(toTime.AddDate(0, 0, 1)) {
				continue
			}
			filtered = append(filtered, p)
		}
		list = filtered
	}
	data, err := s.LocationMap(r.Context(), list)
	if err != nil {
		writeError(w, http.StatusServiceUnavailable, "map unavailable")
		return
	}
	writeJSON(w, http.StatusOK, data)
}

func (s *Server) albumList(w http.ResponseWriter, key string) ([]*library.Photo, bool) {
	if key == "" || key == AllAlbum {
		return s.Lib.All(), true
	}
	list, ok := s.Lib.Photos(key)
	if !ok {
		writeError(w, http.StatusNotFound, "album not found")
		return nil, false
	}
	return list, true
}

func (s *Server) tags(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	if s.Tags == nil {
		writeJSON(w, http.StatusOK, processing.TagsData{State: "disabled", Tags: []processing.TagSummary{}})
		return
	}
	list, ok := s.albumList(w, r.URL.Query().Get("album"))
	if !ok {
		return
	}
	data, err := s.Tags(r.Context(), list)
	if err != nil {
		writeError(w, http.StatusServiceUnavailable, "tags unavailable")
		return
	}
	writeJSON(w, http.StatusOK, data)
}

func (s *Server) photoTags(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	if s.PhotoTags == nil {
		writeError(w, http.StatusNotFound, "tags disabled")
		return
	}
	p, ok := s.photo(w, r)
	if !ok {
		return
	}
	tags, err := s.PhotoTags(r.Context(), p)
	if err != nil {
		writeError(w, http.StatusServiceUnavailable, "tags unavailable")
		return
	}
	if tags == nil {
		tags = []processing.PhotoTag{}
	}
	writeJSON(w, http.StatusOK, struct {
		Photo string                `json:"photo"`
		Tags  []processing.PhotoTag `json:"tags"`
	}{p.ID, tags})
}

func (s *Server) updatePhotoTag(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	if s.UpdatePhotoTag == nil {
		writeError(w, http.StatusNotFound, "tags disabled")
		return
	}
	p, ok := s.photo(w, r)
	if !ok {
		return
	}
	var req processing.TagAction
	dec := json.NewDecoder(io.LimitReader(r.Body, 4096))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&req); err != nil || dec.Decode(new(any)) != io.EOF {
		writeError(w, http.StatusBadRequest, "invalid tag request")
		return
	}
	tags, err := s.UpdatePhotoTag(r.Context(), p, req)
	switch {
	case errors.Is(err, processing.ErrInvalidTag):
		writeError(w, http.StatusBadRequest, "invalid tag")
		return
	case errors.Is(err, processing.ErrInvalidTagAction):
		writeError(w, http.StatusBadRequest, "invalid tag action")
		return
	case errors.Is(err, processing.ErrTagNotFound):
		writeError(w, http.StatusNotFound, "tag not found")
		return
	case errors.Is(err, processing.ErrPhotoNotIndexed):
		writeError(w, http.StatusConflict, "photo not indexed")
		return
	case errors.Is(err, processing.ErrSourceUnavailable), err != nil:
		writeError(w, http.StatusServiceUnavailable, "tags unavailable")
		return
	}
	if tags == nil {
		tags = []processing.PhotoTag{}
	}
	writeJSON(w, http.StatusOK, struct {
		Photo string                `json:"photo"`
		Tags  []processing.PhotoTag `json:"tags"`
	}{p.ID, tags})
}

func (s *Server) duplicates(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	if s.Duplicates == nil {
		writeJSON(w, http.StatusOK, processing.DuplicatesData{State: "disabled", Groups: []processing.DuplicateGroup{}})
		return
	}
	list, ok := s.albumList(w, r.URL.Query().Get("album"))
	if !ok {
		return
	}
	data, err := s.Duplicates(r.Context(), list)
	if err != nil {
		writeError(w, http.StatusServiceUnavailable, "duplicates unavailable")
		return
	}
	writeJSON(w, http.StatusOK, data)
}
