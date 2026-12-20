package api

import (
	"bytes"
	"context"
	"encoding/json"
	"image"
	"io"
	"log"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"testing/fstest"
	"time"

	"piphotos/internal/library"
	"piphotos/internal/processing"
	"piphotos/internal/storage"
	"piphotos/internal/testutil"
	"piphotos/internal/thumbs"
)

type env struct {
	t    *testing.T
	root string
	lib  *library.Library
	th   *thumbs.Service
	srv  *Server
	h    http.Handler
}

func newEnv(t *testing.T) *env {
	t.Helper()
	root := t.TempDir()
	lib, err := library.New(root)
	if err != nil {
		t.Fatal(err)
	}
	lib.SetLogger(t.Logf)
	th, err := thumbs.New(t.TempDir(), 1, func(p *library.Photo) (string, error) { return lib.Resolve(p.Path) })
	if err != nil {
		t.Fatal(err)
	}
	th.SetLogger(t.Logf)
	srv := &Server{
		Lib:       lib,
		Thumbs:    th,
		MaxUpload: 1 << 20,
		Web: fstest.MapFS{
			"index.html": {Data: []byte("<!doctype html><title>PiPhotos</title>")},
			"files.html": {Data: []byte("<!doctype html><title>PiPhotos Files</title>")},
			"app.js":     {Data: []byte("//js")},
			"files.js":   {Data: []byte("//filesjs")},
			"style.css":  {Data: []byte("/*css*/")},
		},
		Now: func() time.Time { return time.Date(2026, 11, 14, 9, 42, 0, 0, time.Local) },
	}
	return &env{t, root, lib, th, srv, srv.Handler()}
}

func (e *env) put(rel string, data []byte) {
	e.t.Helper()
	full := filepath.Join(e.root, filepath.FromSlash(rel))
	os.MkdirAll(filepath.Dir(full), 0o755)
	if err := os.WriteFile(full, data, 0o644); err != nil {
		e.t.Fatal(err)
	}
}

func (e *env) scan() {
	e.t.Helper()
	if err := e.lib.Scan(); err != nil {
		e.t.Fatal(err)
	}
}

func (e *env) do(req *http.Request) *httptest.ResponseRecorder {
	rec := httptest.NewRecorder()
	e.h.ServeHTTP(rec, req)
	return rec
}

func (e *env) get(path string) *httptest.ResponseRecorder {
	return e.do(httptest.NewRequest("GET", path, nil))
}

func decode[T any](t *testing.T, rec *httptest.ResponseRecorder) T {
	t.Helper()
	var v T
	if err := json.Unmarshal(rec.Body.Bytes(), &v); err != nil {
		t.Fatalf("bad JSON %q: %v", rec.Body.String(), err)
	}
	return v
}

func jpg(t *testing.T) []byte { return testutil.JPEG(t, testutil.Landscape(400, 200), 0, "") }

func TestHealthz(t *testing.T) {
	e := newEnv(t)
	rec := e.get("/healthz")
	if rec.Code != 200 || rec.Body.String() != "ok" {
		t.Fatalf("healthz = %d %q", rec.Code, rec.Body)
	}
}

func TestWebApp(t *testing.T) {
	e := newEnv(t)
	for path, want := range map[string]string{"/": "PiPhotos", "/app.js": "//js", "/style.css": "/*css*/"} {
		rec := e.get(path)
		if rec.Code != 200 || !strings.Contains(rec.Body.String(), want) {
			t.Errorf("GET %s = %d %q", path, rec.Code, rec.Body)
		}
	}
	if rec := e.get("/nope"); rec.Code != 404 {
		t.Errorf("GET /nope = %d, want 404", rec.Code)
	}
}

func TestAlbumsAndPhotos(t *testing.T) {
	e := newEnv(t)
	e.put("loose.jpg", jpg(t))
	e.put("Trip/old.jpg", testutil.JPEG(t, testutil.Landscape(400, 200), 1, "2020:01:01 12:00:00"))
	e.put("Trip/new.jpg", testutil.JPEG(t, testutil.Landscape(400, 200), 1, "2024:05:06 07:08:09"))
	b, _ := os.ReadFile("../../testdata/sample.heic")
	e.put("Trip/IMG_1.HEIC", b)
	e.scan()

	rec := e.get("/api/albums")
	if rec.Code != 200 {
		t.Fatalf("albums = %d", rec.Code)
	}
	albums := decode[[]albumJSON](t, rec)
	if len(albums) != 3 || albums[0].Key != AllAlbum || albums[0].Count != 4 ||
		albums[1].Name != "Trip" || albums[1].Count != 3 || albums[2].Name != "Unsorted" {
		t.Fatalf("albums = %+v", albums)
	}
	if albums[1].Cover == "" {
		t.Error("album has no cover")
	}

	rec = e.get("/api/albums/Trip")
	if rec.Code != 200 {
		t.Fatalf("album = %d", rec.Code)
	}
	resp := decode[struct{ Photos []photoJSON }](t, rec)
	if len(resp.Photos) != 3 {
		t.Fatalf("photos = %+v", resp.Photos)
	}
	// Newest first: the HEIC has no EXIF date so uses its (recent) mtime.
	names := []string{resp.Photos[0].Name, resp.Photos[1].Name, resp.Photos[2].Name}
	if names[0] != "IMG_1.HEIC" || names[1] != "new.jpg" || names[2] != "old.jpg" {
		t.Errorf("order = %v", names)
	}
	if got := resp.Photos[1].Taken; got != "2024-05-06T07:08:09" {
		t.Errorf("taken = %q", got)
	}
	p := resp.Photos[0]
	if p.Format != "heic" || p.Width != 400 || p.Height != 200 || p.ThumbReady ||
		!strings.HasPrefix(p.Thumb, "/api/photos/"+p.ID+"/thumb?v=") {
		t.Errorf("photo = %+v", p)
	}

	if rec := e.get("/api/albums/" + AllAlbum); rec.Code != 200 || len(decode[struct{ Photos []photoJSON }](t, rec).Photos) != 4 {
		t.Errorf("all photos = %d %s", rec.Code, rec.Body)
	}
	if rec := e.get("/api/albums/Nope"); rec.Code != 404 {
		t.Errorf("missing album = %d", rec.Code)
	}
	if rec := e.get("/api/albums/" + url.PathEscape("Unsorted")); rec.Code != 200 {
		t.Errorf("Unsorted = %d", rec.Code)
	}
}

func TestThumbPendingThenReady(t *testing.T) {
	e := newEnv(t)
	e.put("a.jpg", jpg(t))
	e.scan()
	p := e.lib.All()[0]
	url := "/api/photos/" + p.ID + "/thumb?v=" + thumbs.Stamp(p)

	rec := e.get(url)
	if rec.Code != 200 || rec.Header().Get("X-Thumb-Pending") != "1" ||
		rec.Header().Get("Cache-Control") != "no-store" || !bytes.Equal(rec.Body.Bytes(), thumbs.Placeholder) {
		t.Fatalf("pending thumb = %d %v", rec.Code, rec.Header())
	}

	// Run the queued job.
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	e.th.Start(ctx)
	deadline := time.Now().Add(5 * time.Second)
	for !e.th.Ready(p, thumbs.Small) && time.Now().Before(deadline) {
		time.Sleep(10 * time.Millisecond)
	}

	rec = e.get(url)
	if rec.Code != 200 || rec.Header().Get("Content-Type") != "image/jpeg" ||
		rec.Header().Get("Cache-Control") != "public, max-age=31536000, immutable" ||
		rec.Header().Get("X-Thumb-Pending") != "" {
		t.Fatalf("ready thumb = %d %v", rec.Code, rec.Header())
	}
	if !bytes.HasPrefix(rec.Body.Bytes(), []byte{0xFF, 0xD8}) {
		t.Error("thumbnail is not a JPEG")
	}

	// Large: pending first, then served once generated.
	lurl := "/api/photos/" + p.ID + "/large?v=" + thumbs.Stamp(p)
	if rec := e.get(lurl); rec.Header().Get("X-Thumb-Pending") != "1" {
		t.Error("large should be pending")
	}
	for !e.th.Ready(p, thumbs.Large) && time.Now().Before(deadline) {
		time.Sleep(10 * time.Millisecond)
	}
	if rec := e.get(lurl); rec.Code != 200 || rec.Header().Get("Content-Type") != "image/jpeg" || rec.Header().Get("X-Thumb-Pending") != "" {
		t.Errorf("large = %d %v", rec.Code, rec.Header())
	}

	// After the original changes the old thumbnail is served as a stale
	// stand-in while the new one is made.
	later := p.ModTime.Add(time.Minute)
	os.Chtimes(filepath.Join(e.root, "a.jpg"), later, later)
	cancel()
	e.scan()
	p2 := e.lib.All()[0]
	rec = e.get("/api/photos/" + p2.ID + "/thumb?v=" + thumbs.Stamp(p2))
	if rec.Header().Get("X-Thumb-Pending") != "1" || !bytes.HasPrefix(rec.Body.Bytes(), []byte{0xFF, 0xD8}) {
		t.Errorf("stale thumb = %v, body starts %x", rec.Header(), rec.Body.Bytes()[:4])
	}
}

func TestOriginal(t *testing.T) {
	e := newEnv(t)
	heicBytes, _ := os.ReadFile("../../testdata/sample.heic")
	e.put("Trip/IMG_1.HEIC", heicBytes)
	e.scan()
	p := e.lib.All()[0]

	rec := e.get("/api/photos/" + p.ID + "/original")
	if rec.Code != 200 || rec.Header().Get("Content-Type") != "image/heic" ||
		!bytes.Equal(rec.Body.Bytes(), heicBytes) || rec.Header().Get("Content-Disposition") != "" {
		t.Fatalf("original = %d %v", rec.Code, rec.Header())
	}
	rec = e.get("/api/photos/" + p.ID + "/original?download=1")
	if cd := rec.Header().Get("Content-Disposition"); cd != `attachment; filename=IMG_1.HEIC` {
		t.Errorf("Content-Disposition = %q", cd)
	}

	// Range requests work, for resumable downloads.
	req := httptest.NewRequest("GET", "/api/photos/"+p.ID+"/original", nil)
	req.Header.Set("Range", "bytes=0-3")
	if rec := e.do(req); rec.Code != 206 || rec.Body.Len() != 4 {
		t.Errorf("range = %d len %d", rec.Code, rec.Body.Len())
	}
}

func TestPathTraversalRejected(t *testing.T) {
	e := newEnv(t)
	e.put("a.jpg", jpg(t))
	e.scan()
	// A real file outside the photos folder.
	outside := filepath.Join(filepath.Dir(e.root), "secret.jpg")
	os.WriteFile(outside, []byte("secret"), 0o644)
	t.Cleanup(func() { os.Remove(outside) })

	for _, rel := range []string{
		"../etc/passwd",
		"../../../../../../etc/passwd",
		"/etc/passwd",
		"../secret.jpg",
		"a/../../secret.jpg",
		outside,
	} {
		id := library.EncodeID(rel)
		for _, kind := range []string{"original", "thumb", "large"} {
			rec := e.get("/api/photos/" + id + "/" + kind)
			if rec.Code != 400 && rec.Code != 404 {
				t.Errorf("%s %q = %d, want 400/404", kind, rel, rec.Code)
			}
			if strings.Contains(rec.Body.String(), "root:") || strings.Contains(rec.Body.String(), "secret") {
				t.Errorf("%s %q leaked file contents", kind, rel)
			}
		}
	}
	for _, id := range []string{"..", "%2e%2e%2fetc%2fpasswd", "not*base64"} {
		rec := e.get("/api/photos/" + id + "/original")
		if rec.Code == http.StatusTemporaryRedirect {
			// ServeMux cleans a literal ".." segment and redirects; the
			// cleaned path must not serve anything either.
			rec = e.get(rec.Header().Get("Location"))
		}
		if rec.Code != 400 && rec.Code != 404 {
			t.Errorf("raw id %q = %d", id, rec.Code)
		}
	}
	// A valid-looking id for a file that exists but was never indexed.
	e.put("later.jpg", jpg(t))
	if rec := e.get("/api/photos/" + library.EncodeID("later.jpg") + "/original"); rec.Code != 404 {
		t.Errorf("unindexed file = %d, want 404", rec.Code)
	}
}

type part struct {
	name string
	data []byte
}

func multipartBody(t *testing.T, parts ...part) (io.Reader, string) {
	t.Helper()
	var buf bytes.Buffer
	mw := multipart.NewWriter(&buf)
	for _, p := range parts {
		w, err := mw.CreateFormFile("file", p.name)
		if err != nil {
			t.Fatal(err)
		}
		w.Write(p.data)
	}
	mw.Close()
	return &buf, mw.FormDataContentType()
}

func (e *env) upload(parts ...part) *httptest.ResponseRecorder {
	body, ct := multipartBody(e.t, parts...)
	req := httptest.NewRequest("POST", "/api/upload", body)
	req.Header.Set("Content-Type", ct)
	return e.do(req)
}

func TestUpload(t *testing.T) {
	e := newEnv(t)
	heicBytes, _ := os.ReadFile("../../testdata/sample.heic")
	rec := e.upload(
		part{"IMG_0001.jpg", jpg(t)},
		part{"IMG_0001.jpg", jpg(t)},     // collision
		part{"IMG_0002.HEIC", heicBytes}, // stored untouched
		part{"../../evil.jpg", jpg(t)},   // directory part stripped
	)
	if rec.Code != 201 {
		t.Fatalf("upload = %d %s", rec.Code, rec.Body)
	}
	resp := decode[struct{ IDs []string }](t, rec)
	if len(resp.IDs) != 4 {
		t.Fatalf("ids = %v", resp.IDs)
	}
	dir := filepath.Join(e.root, "Uploads", "2026", "11")
	for _, name := range []string{"IMG_0001.jpg", "IMG_0001-1.jpg", "IMG_0002.HEIC", "evil.jpg"} {
		if _, err := os.Stat(filepath.Join(dir, name)); err != nil {
			t.Errorf("%s not stored: %v", name, err)
		}
	}
	if fi, err := os.Stat(filepath.Join(dir, "IMG_0001.jpg")); err == nil && fi.Mode().Perm() != 0o644 {
		t.Errorf("uploaded file mode = %v, want 0644", fi.Mode().Perm())
	}
	if got, _ := os.ReadFile(filepath.Join(dir, "IMG_0002.HEIC")); !bytes.Equal(got, heicBytes) {
		t.Error("HEIC was modified on upload")
	}
	if _, err := os.Stat(filepath.Join(filepath.Dir(e.root), "evil.jpg")); err == nil {
		t.Error("upload escaped the photos folder")
	}
	// Indexed immediately, in the Uploads album.
	for _, id := range resp.IDs {
		p, err := e.lib.Get(id)
		if err != nil || p.Album != "Uploads" {
			t.Errorf("uploaded %s not indexed: %v %+v", id, err, p)
		}
	}
	if matches, _ := filepath.Glob(filepath.Join(dir, ".upload-*")); len(matches) != 0 {
		t.Errorf("temp files left behind: %v", matches)
	}

	// A third upload with the same name gets -2.
	if rec := e.upload(part{"IMG_0001.jpg", jpg(t)}); rec.Code != 201 {
		t.Fatalf("upload = %d", rec.Code)
	}
	if _, err := os.Stat(filepath.Join(dir, "IMG_0001-2.jpg")); err != nil {
		t.Error("second collision not renamed to -2")
	}
}

func TestUploadHEICWithWrongExtension(t *testing.T) {
	e := newEnv(t)
	heicBytes, _ := os.ReadFile("../../testdata/sample.heic")
	rec := e.upload(part{"photo.jpg", heicBytes})
	if rec.Code != 201 {
		t.Fatalf("upload = %d %s", rec.Code, rec.Body)
	}
	id := decode[struct{ IDs []string }](t, rec).IDs[0]
	p, _ := e.lib.Get(id)
	if p.Format != library.HEIC || p.Name != "photo.jpg" {
		t.Errorf("photo = %+v", p)
	}
	if rec := e.get("/api/photos/" + id + "/original"); rec.Header().Get("Content-Type") != "image/heic" {
		t.Errorf("content type = %q", rec.Header().Get("Content-Type"))
	}
}

func TestUploadNonImage(t *testing.T) {
	e := newEnv(t)
	rec := e.upload(part{"notes.jpg", []byte("this is not an image at all")})
	if rec.Code != http.StatusUnsupportedMediaType {
		t.Fatalf("non-image upload = %d %s", rec.Code, rec.Body)
	}
	dir := filepath.Join(e.root, "Uploads", "2026", "11")
	entries, _ := os.ReadDir(dir)
	if len(entries) != 0 {
		t.Errorf("files left after rejected upload: %v", entries)
	}
	// A Live Photo .mov is not accepted either.
	rec = e.upload(part{"IMG_0001.MOV", []byte("\x00\x00\x00\x14ftypqt  \x00\x00\x00\x00qt  ")})
	if rec.Code != http.StatusUnsupportedMediaType {
		t.Errorf("mov upload = %d", rec.Code)
	}
}

func TestUploadTooLarge(t *testing.T) {
	e := newEnv(t)
	e.srv.MaxUpload = 64 << 10
	big := testutil.JPEG(t, noise(1000, 1000), 0, "")
	if int64(len(big)) <= e.srv.MaxUpload {
		t.Fatalf("test image only %d bytes", len(big))
	}
	rec := e.upload(part{"big.jpg", big})
	if rec.Code != http.StatusRequestEntityTooLarge {
		t.Fatalf("oversized upload = %d %s", rec.Code, rec.Body)
	}
	entries, _ := os.ReadDir(filepath.Join(e.root, "Uploads", "2026", "11"))
	if len(entries) != 0 {
		t.Errorf("files left after oversized upload: %v", entries)
	}

	// Exactly at the limit is fine.
	e.srv.MaxUpload = int64(len(big))
	if rec := e.upload(part{"big.jpg", big}); rec.Code != 201 {
		t.Errorf("upload at the limit = %d %s", rec.Code, rec.Body)
	}
}

func TestUploadBadRequests(t *testing.T) {
	e := newEnv(t)
	req := httptest.NewRequest("POST", "/api/upload", strings.NewReader("x"))
	req.Header.Set("Content-Type", "text/plain")
	if rec := e.do(req); rec.Code != 400 {
		t.Errorf("non-multipart = %d", rec.Code)
	}
	body, ct := multipartBody(t)
	req = httptest.NewRequest("POST", "/api/upload", body)
	req.Header.Set("Content-Type", ct)
	if rec := e.do(req); rec.Code != 400 {
		t.Errorf("empty multipart = %d", rec.Code)
	}
	if rec := e.get("/api/upload"); rec.Code != 405 {
		t.Errorf("GET upload = %d, want 405", rec.Code)
	}
}

func TestStatus(t *testing.T) {
	e := newEnv(t)
	rec := e.get("/api/status")
	s := decode[struct {
		Photos     int
		LastBackup *string
	}](t, rec)
	if rec.Code != 200 || s.LastBackup != nil {
		t.Fatalf("status = %d %s", rec.Code, rec.Body)
	}
	stamp := filepath.Join(t.TempDir(), "last-backup")
	os.WriteFile(stamp, nil, 0o644)
	when := time.Date(2026, 11, 14, 2, 14, 0, 0, time.Local)
	os.Chtimes(stamp, when, when)
	e.srv.BackupStamp = stamp
	s = decode[struct {
		Photos     int
		LastBackup *string
	}](t, e.get("/api/status"))
	if s.LastBackup == nil || *s.LastBackup != "2026-11-14T02:14:00" {
		t.Errorf("lastBackup = %v", s.LastBackup)
	}
}

func TestSanitizeName(t *testing.T) {
	cases := map[string]string{
		"IMG_0001.HEIC":       "IMG_0001.HEIC",
		"../../etc/passwd":    "passwd.jpg",
		`C:\Users\me\pic.png`: "pic.png",
		".hidden.jpg":         "hidden.jpg",
		"":                    "upload.jpg",
		"bad\x00name\n.jpg":   "badname.jpg",
		"no-extension":        "no-extension.jpg",
		"  spaced.jpg ":       "spaced.jpg",
	}
	for in, want := range cases {
		if got := SanitizeName(in, library.JPEG); got != want {
			t.Errorf("SanitizeName(%q) = %q, want %q", in, got, want)
		}
	}
	if got := SanitizeName("IMG", library.HEIC); got != "IMG.heic" {
		t.Errorf("heic ext = %q", got)
	}
	long := strings.Repeat("é", 300) + ".jpg"
	if got := SanitizeName(long, library.JPEG); len(got) > 200 || !strings.HasSuffix(got, ".jpg") {
		t.Errorf("long name = %d bytes", len(got))
	}
}

func TestFreeName(t *testing.T) {
	dir := t.TempDir()
	for _, want := range []string{"a.jpg", "a-1.jpg", "a-2.jpg"} {
		got, err := FreeName(dir, "a.jpg")
		if err != nil || got != want {
			t.Fatalf("FreeName = %q, %v; want %q", got, err, want)
		}
		os.WriteFile(filepath.Join(dir, got), nil, 0o644)
	}
	if got, _ := FreeName(dir, "b"); got != "b" {
		t.Errorf("no-ext = %q", got)
	}
}

func TestLogging(t *testing.T) {
	var buf bytes.Buffer
	logger := log.Writer()
	log.SetOutput(&buf)
	defer log.SetOutput(logger)

	h := Logging(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(418) }))
	h.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest("GET", "/x", nil))
	if !strings.Contains(buf.String(), "GET /x 418 ") {
		t.Errorf("log line = %q", buf.String())
	}
}

// noise is an image that JPEG cannot compress much.
func noise(w, h int) *image.RGBA {
	img := image.NewRGBA(image.Rect(0, 0, w, h))
	x := uint32(1)
	for i := range img.Pix {
		x ^= x << 13
		x ^= x >> 17
		x ^= x << 5
		img.Pix[i] = byte(x)
	}
	return img
}

func TestLargeWaitAnswersWhenReady(t *testing.T) {
	e := newEnv(t)
	e.put("a.jpg", jpg(t))
	e.scan()
	p := e.lib.All()[0]
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	e.th.Start(ctx)

	start := time.Now()
	rec := e.get("/api/photos/" + p.ID + "/large?v=" + thumbs.Stamp(p) + "&wait=1")
	if rec.Code != 200 || rec.Header().Get("X-Thumb-Pending") != "" || !bytes.HasPrefix(rec.Body.Bytes(), []byte{0xFF, 0xD8}) {
		t.Fatalf("wait=1 = %d %v", rec.Code, rec.Header())
	}
	if d := time.Since(start); d > 5*time.Second {
		t.Errorf("took %v", d)
	}
}

func TestLargeWaitGivesUpWithContext(t *testing.T) {
	e := newEnv(t) // workers never started: the job can't finish
	e.put("a.jpg", jpg(t))
	e.scan()
	p := e.lib.All()[0]
	ctx, cancel := context.WithTimeout(context.Background(), 100*time.Millisecond)
	defer cancel()
	req := httptest.NewRequest("GET", "/api/photos/"+p.ID+"/large?wait=1", nil).WithContext(ctx)
	rec := e.do(req)
	if rec.Header().Get("X-Thumb-Pending") != "1" {
		t.Errorf("expected placeholder after the client gave up, got %v", rec.Header())
	}
}

func TestMapDisabledByDefault(t *testing.T) {
	e := newEnv(t)
	w := httptest.NewRecorder()
	e.h.ServeHTTP(w, httptest.NewRequest("GET", "/api/map", nil))
	if w.Code != 200 || !strings.Contains(w.Body.String(), `"state":"disabled"`) || w.Header().Get("Cache-Control") != "no-store" {
		t.Fatalf("map response %v", w)
	}
}

func TestMapDateRangeFilter(t *testing.T) {
	e := newEnv(t)
	dates := map[string]string{
		"a.jpg": "2024:01:10 12:00:00",
		"b.jpg": "2024:06:15 12:00:00",
		"c.jpg": "2025:02:20 12:00:00",
	}
	ids := map[string]string{}
	for name, exifDate := range dates {
		data := testutil.JPEG(t, testutil.Landscape(40, 24), 1, exifDate)
		if err := os.WriteFile(filepath.Join(e.root, name), data, 0o600); err != nil {
			t.Fatal(err)
		}
		p, err := e.lib.Add(name)
		if err != nil {
			t.Fatal(err)
		}
		ids[name] = p.ID
	}

	var gotIDs []string
	e.srv.LocationMap = func(_ context.Context, photos []*library.Photo) (processing.MapData, error) {
		gotIDs = nil
		for _, p := range photos {
			gotIDs = append(gotIDs, p.ID)
		}
		return processing.MapData{State: "ready", Places: []processing.MapPlace{}, Links: [][2]string{}}, nil
	}

	call := func(query string) int {
		t.Helper()
		rec := e.do(httptest.NewRequest("GET", "/api/map"+query, nil))
		return rec.Code
	}
	has := func(want ...string) bool {
		if len(gotIDs) != len(want) {
			return false
		}
		set := map[string]bool{}
		for _, id := range gotIDs {
			set[id] = true
		}
		for _, w := range want {
			if !set[w] {
				return false
			}
		}
		return true
	}

	if code := call("?from=2024-01-10&to=2024-06-15"); code != 200 || !has(ids["a.jpg"], ids["b.jpg"]) {
		t.Fatalf("inclusive range: code=%d got=%v", code, gotIDs)
	}
	if code := call("?from=2025-01-01"); code != 200 || !has(ids["c.jpg"]) {
		t.Fatalf("from-only: code=%d got=%v", code, gotIDs)
	}
	if code := call("?to=2024-01-10"); code != 200 || !has(ids["a.jpg"]) {
		t.Fatalf("to-only: code=%d got=%v", code, gotIDs)
	}
	if code := call("?from=not-a-date"); code != http.StatusBadRequest {
		t.Fatalf("bad from status=%d, want 400", code)
	}
	if code := call("?to=2024-99-01"); code != http.StatusBadRequest {
		t.Fatalf("bad to status=%d, want 400", code)
	}
	if code := call("?from=2025-01-01&to=2024-01-01"); code != http.StatusBadRequest {
		t.Fatalf("inverted range status=%d, want 400", code)
	}
}

func TestTagsAndDuplicatesDisabledByDefault(t *testing.T) {
	e := newEnv(t)
	e.put("a.jpg", jpg(t))
	e.scan()
	id := e.lib.All()[0].ID

	rec := e.get("/api/tags")
	if rec.Code != 200 || !strings.Contains(rec.Body.String(), `"state":"disabled"`) || rec.Header().Get("Cache-Control") != "no-store" {
		t.Fatalf("tags disabled response: %d %s", rec.Code, rec.Body.String())
	}
	rec = e.get("/api/duplicates")
	if rec.Code != 200 || !strings.Contains(rec.Body.String(), `"state":"disabled"`) || rec.Header().Get("Cache-Control") != "no-store" {
		t.Fatalf("duplicates disabled response: %d %s", rec.Code, rec.Body.String())
	}
	if rec := e.get("/api/photos/" + id + "/tags"); rec.Code != http.StatusNotFound {
		t.Fatalf("photo tags disabled GET = %d, want 404", rec.Code)
	}
	req := httptest.NewRequest("POST", "/api/photos/"+id+"/tags", strings.NewReader(`{"action":"add","value":"dog"}`))
	if rec := e.do(req); rec.Code != http.StatusNotFound {
		t.Fatalf("photo tags disabled POST = %d, want 404", rec.Code)
	}
}

func TestTagsAndDuplicatesEndpoints(t *testing.T) {
	e := newEnv(t)
	e.put("a.jpg", jpg(t))
	e.scan()
	id := e.lib.All()[0].ID

	e.srv.Tags = func(_ context.Context, photos []*library.Photo) (processing.TagsData, error) {
		return processing.TagsData{
			State: "ready",
			Tags:  []processing.TagSummary{{Value: "dog", Count: len(photos), Photos: []string{photos[0].ID}}},
		}, nil
	}
	e.srv.PhotoTags = func(_ context.Context, _ *library.Photo) ([]processing.PhotoTag, error) {
		return []processing.PhotoTag{{Value: "dog", Origin: "manual", Decision: "accepted"}}, nil
	}
	e.srv.UpdatePhotoTag = func(_ context.Context, _ *library.Photo, req processing.TagAction) ([]processing.PhotoTag, error) {
		switch req.Action {
		case "bad":
			return nil, processing.ErrInvalidTagAction
		case "invalid":
			return nil, processing.ErrInvalidTag
		case "missing":
			return nil, processing.ErrTagNotFound
		case "unindexed":
			return nil, processing.ErrPhotoNotIndexed
		default:
			return []processing.PhotoTag{{Value: req.Value, Origin: "manual", Decision: "accepted"}}, nil
		}
	}
	e.srv.Duplicates = func(_ context.Context, photos []*library.Photo) (processing.DuplicatesData, error) {
		return processing.DuplicatesData{
			State:  "ready",
			Groups: []processing.DuplicateGroup{{Method: "exact", Photos: []string{photos[0].ID}}},
		}, nil
	}

	if rec := e.get("/api/tags"); rec.Code != 200 || !strings.Contains(rec.Body.String(), `"value":"dog"`) {
		t.Fatalf("GET /api/tags = %d %s", rec.Code, rec.Body.String())
	}
	if rec := e.get("/api/tags?album=nope"); rec.Code != http.StatusNotFound {
		t.Fatalf("GET /api/tags unknown album = %d, want 404", rec.Code)
	}
	if rec := e.get("/api/photos/" + id + "/tags"); rec.Code != 200 || !strings.Contains(rec.Body.String(), `"value":"dog"`) {
		t.Fatalf("GET photo tags = %d %s", rec.Code, rec.Body.String())
	}
	for _, tc := range []struct {
		body string
		want int
	}{
		{`{"action":"add","value":"cat"}`, http.StatusOK},
		{`{"action":"add","value":"cat","extra":1}`, http.StatusBadRequest},
		{`{"action":"add","value":"cat"} {}`, http.StatusBadRequest},
		{`{"action":"bad","value":"cat"}`, http.StatusBadRequest},
		{`{"action":"invalid","value":"cat"}`, http.StatusBadRequest},
		{`{"action":"missing","value":"cat"}`, http.StatusNotFound},
		{`{"action":"unindexed","value":"cat"}`, http.StatusConflict},
	} {
		req := httptest.NewRequest("POST", "/api/photos/"+id+"/tags", strings.NewReader(tc.body))
		if rec := e.do(req); rec.Code != tc.want {
			t.Errorf("POST %s = %d, want %d (%s)", tc.body, rec.Code, tc.want, rec.Body.String())
		}
	}
	if rec := e.get("/api/duplicates"); rec.Code != 200 || !strings.Contains(rec.Body.String(), `"method":"exact"`) {
		t.Fatalf("GET /api/duplicates = %d %s", rec.Code, rec.Body.String())
	}
	if rec := e.get("/api/duplicates?album=nope"); rec.Code != http.StatusNotFound {
		t.Fatalf("GET /api/duplicates unknown album = %d, want 404", rec.Code)
	}
}

func TestPeopleDisabledByDefaultAndEnabledEndpoints(t *testing.T) {
	e := newEnv(t)
	e.put("a.jpg", jpg(t))
	e.scan()

	if rec := e.get("/api/people"); rec.Code != 200 || !strings.Contains(rec.Body.String(), `"state":"disabled"`) {
		t.Fatalf("people disabled = %d %s", rec.Code, rec.Body.String())
	}
	for _, path := range []string{"/api/people/1", "/api/faces/1/crop"} {
		if rec := e.get(path); rec.Code != http.StatusNotFound {
			t.Fatalf("GET %s disabled = %d, want 404", path, rec.Code)
		}
	}
	for _, path := range []string{"/api/people/1", "/api/faces/1", "/api/people/purge"} {
		if rec := e.do(httptest.NewRequest("POST", path, strings.NewReader(`{}`))); rec.Code != http.StatusNotFound {
			t.Fatalf("POST %s disabled = %d, want 404", path, rec.Code)
		}
	}

	// Enable callbacks.
	e.srv.People = func(_ context.Context, photos []*library.Photo) (processing.PeopleData, error) {
		return processing.PeopleData{
			State:  "ready",
			People: []processing.PersonSummary{{ID: 1, Name: "Alice", Count: 1, CoverFace: 1, Photos: []string{photos[0].ID}}},
		}, nil
	}
	e.srv.Person = func(_ context.Context, id int64, photos []*library.Photo) (processing.PersonDetail, error) {
		if id == 99 {
			return processing.PersonDetail{}, processing.ErrPersonNotFound
		}
		return processing.PersonDetail{ID: id, Name: "Alice", Faces: []processing.FaceItem{{ID: 1, Photo: photos[0].ID, Status: "confirmed", Quality: 0.9}}}, nil
	}
	e.srv.UpdatePerson = func(_ context.Context, id int64, req processing.PersonAction) error {
		if req.Action == "bad" {
			return processing.ErrInvalidPersonInput
		}
		return nil
	}
	e.srv.UpdateFace = func(_ context.Context, id int64, req processing.FaceAction) error {
		if id == 99 {
			return processing.ErrFaceNotFound
		}
		return nil
	}
	e.srv.PurgePeople = func(_ context.Context) error { return nil }

	if rec := e.get("/api/people"); rec.Code != 200 || !strings.Contains(rec.Body.String(), `"name":"Alice"`) {
		t.Fatalf("GET /api/people = %d %s", rec.Code, rec.Body.String())
	}
	if rec := e.get("/api/people/1"); rec.Code != 200 || !strings.Contains(rec.Body.String(), `"status":"confirmed"`) {
		t.Fatalf("GET /api/people/1 = %d %s", rec.Code, rec.Body.String())
	}
	if rec := e.get("/api/people/99"); rec.Code != http.StatusNotFound {
		t.Fatalf("GET missing person = %d, want 404", rec.Code)
	}
	if rec := e.do(httptest.NewRequest("POST", "/api/people/1", strings.NewReader(`{"action":"rename","name":"Bob"}`))); rec.Code != 200 {
		t.Fatalf("POST rename = %d %s", rec.Code, rec.Body.String())
	}
	if rec := e.do(httptest.NewRequest("POST", "/api/people/1", strings.NewReader(`{"action":"bad"}`))); rec.Code != 400 {
		t.Fatalf("POST bad = %d, want 400", rec.Code)
	}
	if rec := e.do(httptest.NewRequest("POST", "/api/faces/99", strings.NewReader(`{"action":"confirm"}`))); rec.Code != 404 {
		t.Fatalf("POST missing face = %d, want 404", rec.Code)
	}
	if rec := e.do(httptest.NewRequest("POST", "/api/people/purge", strings.NewReader(`{}`))); rec.Code != 200 {
		t.Fatalf("POST purge = %d %s", rec.Code, rec.Body.String())
	}
}

func TestFavoritesAPI(t *testing.T) {
	e := newEnv(t)
	e.put("a.jpg", jpg(t))
	e.scan()
	p := e.lib.All()[0]

	// Disabled by default.
	if rec := e.get("/api/favorites"); rec.Code != 200 || !strings.Contains(rec.Body.String(), `"state":"disabled"`) {
		t.Fatalf("GET /api/favorites disabled = %d %s", rec.Code, rec.Body.String())
	}
	if rec := e.do(httptest.NewRequest("POST", "/api/photos/"+p.ID+"/favorite", strings.NewReader(`{"favorite":true}`))); rec.Code != http.StatusServiceUnavailable {
		t.Fatalf("POST favorite disabled = %d, want 503", rec.Code)
	}

	// Enable callbacks.
	favSet := map[string]bool{}
	e.srv.Favorites = func(_ context.Context, photos []*library.Photo) (processing.FavoritesData, error) {
		ids := []string{}
		for _, ph := range photos {
			if favSet[ph.ID] {
				ids = append(ids, ph.ID)
			}
		}
		return processing.FavoritesData{State: "ready", Photos: ids}, nil
	}
	e.srv.SetFavorite = func(_ context.Context, ph *library.Photo, fav bool) (bool, error) {
		favSet[ph.ID] = fav
		return fav, nil
	}

	if rec := e.do(httptest.NewRequest("POST", "/api/photos/"+p.ID+"/favorite", strings.NewReader(`{"favorite":true,"extra":1}`))); rec.Code != http.StatusBadRequest {
		t.Fatalf("POST unknown field = %d, want 400", rec.Code)
	}
	if rec := e.do(httptest.NewRequest("POST", "/api/photos/"+p.ID+"/favorite", strings.NewReader(`{"favorite":true}`))); rec.Code != 200 || !strings.Contains(rec.Body.String(), `"favorite":true`) {
		t.Fatalf("POST favorite true = %d %s", rec.Code, rec.Body.String())
	}
	if rec := e.get("/api/favorites"); rec.Code != 200 || !strings.Contains(rec.Body.String(), p.ID) {
		t.Fatalf("GET /api/favorites after set = %d %s", rec.Code, rec.Body.String())
	}
	if rec := e.do(httptest.NewRequest("POST", "/api/photos/"+p.ID+"/favorite", strings.NewReader(`{"favorite":false}`))); rec.Code != 200 || !strings.Contains(rec.Body.String(), `"favorite":false`) {
		t.Fatalf("POST favorite false = %d %s", rec.Code, rec.Body.String())
	}
	if rec := e.get("/api/favorites"); rec.Code != 200 || strings.Contains(rec.Body.String(), p.ID) {
		t.Fatalf("GET /api/favorites after unset = %d %s", rec.Code, rec.Body.String())
	}
}

func TestTrashAPI(t *testing.T) {
	e := newEnv(t)
	e.put("a.jpg", jpg(t))
	e.scan()
	p := e.lib.All()[0]

	var trashedPaths, purgedPaths []string
	e.srv.OnTrash = func(_ context.Context, paths []string) error {
		trashedPaths = append(trashedPaths, paths...)
		return nil
	}
	e.srv.OnPurgeTrash = func(_ context.Context, paths []string) error {
		purgedPaths = append(purgedPaths, paths...)
		return nil
	}

	// Trash photo via API.
	if rec := e.do(httptest.NewRequest("POST", "/api/photos/trash", strings.NewReader(`{"ids":["`+p.ID+`"]}`))); rec.Code != 200 || !strings.Contains(rec.Body.String(), `"trashed":1`) {
		t.Fatalf("POST trash = %d %s", rec.Code, rec.Body.String())
	}
	if len(trashedPaths) != 1 || trashedPaths[0] != "a.jpg" {
		t.Fatalf("OnTrash paths = %v, want [a.jpg]", trashedPaths)
	}
	// Trash list contains 1 item with thumb URL.
	rec := e.get("/api/trash")
	if rec.Code != 200 {
		t.Fatalf("GET /api/trash = %d %s", rec.Code, rec.Body.String())
	}
	var listed struct {
		Items []struct {
			ID    string `json:"id"`
			Thumb string `json:"thumb"`
		} `json:"items"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &listed); err != nil || len(listed.Items) != 1 {
		t.Fatalf("unexpected trash list: %s err=%v", rec.Body.String(), err)
	}
	item := listed.Items[0]

	// Trash preview returns JPEG.
	trec := e.get(item.Thumb)
	if trec.Code != 200 || trec.Header().Get("Content-Type") != "image/jpeg" || !bytes.HasPrefix(trec.Body.Bytes(), []byte{0xFF, 0xD8}) {
		t.Fatalf("GET trash thumb = %d ct=%s", trec.Code, trec.Header().Get("Content-Type"))
	}

	// Restore brings photo back.
	if rrec := e.do(httptest.NewRequest("POST", "/api/trash/"+item.ID+"/restore", nil)); rrec.Code != 200 || !strings.Contains(rrec.Body.String(), `"restored":true`) {
		t.Fatalf("POST restore = %d %s", rrec.Code, rrec.Body.String())
	}
	if len(e.lib.All()) != 1 {
		t.Fatalf("expected 1 active photo after restore, got %d", len(e.lib.All()))
	}

	// Trash again, then delete permanently via DELETE /api/trash/{id}.
	if rec := e.do(httptest.NewRequest("POST", "/api/photos/trash", strings.NewReader(`{"ids":["`+p.ID+`"]}`))); rec.Code != 200 {
		t.Fatalf("second trash = %d", rec.Code)
	}
	if drec := e.do(httptest.NewRequest("DELETE", "/api/trash/"+item.ID, nil)); drec.Code != 200 || !strings.Contains(drec.Body.String(), `"deleted":true`) {
		t.Fatalf("DELETE trash item = %d %s", drec.Code, drec.Body.String())
	}
	if len(purgedPaths) != 1 || purgedPaths[0] != "a.jpg" {
		t.Fatalf("OnPurgeTrash paths = %v, want [a.jpg]", purgedPaths)
	}
	if erec := e.do(httptest.NewRequest("POST", "/api/trash/empty", nil)); erec.Code != 200 {
		t.Fatalf("POST empty trash = %d %s", erec.Code, erec.Body.String())
	}
}

func TestStorageEndpoints(t *testing.T) {
	e := newEnv(t)
	driveRoot := filepath.Dir(e.root)
	// Put a test photo in e.root so PhotoByPath attaches photoId/thumb.
	e.put("album1/pic.jpg", jpg(t))
	e.scan()
	p := e.lib.All()[0]
	relPhotosDir, err := filepath.Rel(driveRoot, e.root)
	if err != nil {
		t.Fatal(err)
	}
	sc, err := storage.New(driveRoot, e.root)
	if err != nil {
		t.Fatal(err)
	}
	e.srv.Storage = sc

	// Tree returns root with disk info.
	rec := e.get("/api/storage?refresh=1")
	if rec.Code != 200 {
		t.Fatalf("GET /api/storage = %d %s", rec.Code, rec.Body.String())
	}
	var tr storage.Tree
	if err := json.Unmarshal(rec.Body.Bytes(), &tr); err != nil {
		t.Fatalf("decode tree: %v", err)
	}
	if tr.Disk.TotalBytes == 0 || tr.Root == nil {
		t.Fatalf("unexpected tree: %+v", tr)
	}

	// Dir listing attaches photoId and thumb.
	drec := e.get("/api/storage/dir?path=" + url.QueryEscape(relPhotosDir+"/album1"))
	if drec.Code != 200 {
		t.Fatalf("GET /api/storage/dir = %d %s", drec.Code, drec.Body.String())
	}
	var listing storage.DirListing
	if err := json.Unmarshal(drec.Body.Bytes(), &listing); err != nil {
		t.Fatalf("decode listing: %v", err)
	}
	if listing.AlbumKey != "album1" || len(listing.Entries) != 1 {
		t.Fatalf("unexpected listing: %+v", listing)
	}
	if listing.Entries[0].PhotoID != p.ID || listing.Entries[0].Thumb != "/api/photos/"+p.ID+"/thumb" {
		t.Fatalf("expected photo link on entry, got %+v", listing.Entries[0])
	}

	// Traversal rejected.
	if bad := e.get("/api/storage/dir?path=../etc"); bad.Code != 400 {
		t.Fatalf("traversal status = %d, want 400", bad.Code)
	}
	if missing := e.get("/api/storage/dir?path=does-not-exist-xyz"); missing.Code != 404 {
		t.Fatalf("missing status = %d, want 404", missing.Code)
	}
	if fpage := e.get("/files"); fpage.Code != 200 || !strings.Contains(fpage.Body.String(), "PiPhotos Files") {
		t.Fatalf("GET /files = %d %s", fpage.Code, fpage.Body.String())
	}
}
