package api

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"log"
	"mime/multipart"
	"net/http"
	"os"
	"path"
	"path/filepath"
	"strings"
	"unicode"
	"unicode/utf8"

	"piphotos/internal/library"
	"piphotos/internal/thumbs"
)

// maxFilesPerRequest bounds the whole request body to this many full-size
// files. The web app sends one file per request so it can show progress.
const maxFilesPerRequest = 50

var (
	errTooLarge = errors.New("file exceeds the upload limit")
	errNotImage = errors.New("not a supported image")
)

type uploadError struct {
	status int
	err    error
}

// upload streams each multipart file to a temp file in the destination
// folder, checks its content really is an image, and renames it into place.
// Whole files are never held in memory.
func (s *Server) upload(w http.ResponseWriter, r *http.Request) {
	defer s.Thumbs.BeginMedia()()
	r.Body = http.MaxBytesReader(w, r.Body, s.MaxUpload*maxFilesPerRequest+1<<20)
	mr, err := r.MultipartReader()
	if err != nil {
		writeError(w, http.StatusBadRequest, "expected a multipart/form-data upload")
		return
	}

	now := s.Now()
	relDir := path.Join(library.UploadsAlbum, now.Format("2006"), now.Format("01"))
	dir := filepath.Join(s.Lib.Root(), filepath.FromSlash(relDir))
	if err := os.MkdirAll(dir, 0o755); err != nil {
		log.Printf("upload: %v", err)
		writeError(w, http.StatusInternalServerError, "cannot create upload folder")
		return
	}

	ids := []string{}
	fail := func(ue uploadError) {
		writeJSON(w, ue.status, map[string]any{"error": ue.err.Error(), "ids": ids})
		if len(ids) > 0 {
			s.Lib.Trigger()
		}
	}
	for {
		part, err := mr.NextPart()
		if err == io.EOF {
			break
		}
		if err != nil {
			var mbe *http.MaxBytesError
			if errors.As(err, &mbe) {
				fail(uploadError{http.StatusRequestEntityTooLarge, errTooLarge})
			} else {
				fail(uploadError{http.StatusBadRequest, fmt.Errorf("malformed upload: %w", err)})
			}
			return
		}
		if part.FileName() == "" {
			part.Close()
			continue // an ordinary form field
		}
		rel, ue := s.saveFile(part, dir, relDir)
		part.Close()
		if ue != nil {
			fail(*ue)
			return
		}
		p, err := s.Lib.Add(rel)
		if err != nil {
			// Sniffed as an image but unreadable (e.g. truncated). Keep the
			// file for the user to inspect, but report it.
			log.Printf("upload: index %s: %v", rel, err)
			fail(uploadError{http.StatusUnprocessableEntity, fmt.Errorf("%s: %w", path.Base(rel), errNotImage)})
			return
		}
		s.Thumbs.Request(p, thumbs.Small)
		ids = append(ids, p.ID)
	}
	if len(ids) == 0 {
		writeError(w, http.StatusBadRequest, "no files in upload")
		return
	}
	s.Lib.Trigger()
	writeJSON(w, http.StatusCreated, map[string]any{"ids": ids})
}

// saveFile writes one part into dir and returns its path relative to the
// photos folder.
func (s *Server) saveFile(part *multipart.Part, dir, relDir string) (string, *uploadError) {
	// Read one byte past the limit to tell "exactly at" from "over".
	src := io.LimitReader(part, s.MaxUpload+1)

	head := make([]byte, library.SniffLen)
	n, err := io.ReadFull(src, head)
	if err != nil && err != io.ErrUnexpectedEOF && err != io.EOF {
		return "", readErr(err)
	}
	head = head[:n]
	format, ok := library.Sniff(head)
	if !ok {
		return "", &uploadError{http.StatusUnsupportedMediaType, fmt.Errorf("%s: %w", part.FileName(), errNotImage)}
	}

	tmp, err := os.CreateTemp(dir, ".upload-*.tmp")
	if err != nil {
		log.Printf("upload: %v", err)
		return "", &uploadError{http.StatusInternalServerError, errors.New("cannot write file")}
	}
	cleanup := func() { tmp.Close(); os.Remove(tmp.Name()) }

	written, err := io.Copy(tmp, io.MultiReader(bytes.NewReader(head), src))
	if err != nil {
		cleanup()
		return "", readErr(err)
	}
	if written > s.MaxUpload {
		cleanup()
		return "", &uploadError{http.StatusRequestEntityTooLarge, fmt.Errorf("%s: %w", part.FileName(), errTooLarge)}
	}
	// CreateTemp makes the file private; photos should be readable by other
	// users (Samba, backups) like any file copied in.
	if err := tmp.Chmod(0o644); err != nil {
		log.Printf("upload: chmod: %v", err) // e.g. FAT/exFAT; harmless
	}
	if err := tmp.Sync(); err != nil {
		cleanup()
		return "", &uploadError{http.StatusInternalServerError, errors.New("cannot write file")}
	}
	if err := tmp.Close(); err != nil {
		os.Remove(tmp.Name())
		return "", &uploadError{http.StatusInternalServerError, errors.New("cannot write file")}
	}

	name := SanitizeName(part.FileName(), format)
	s.uploadMu.Lock()
	defer s.uploadMu.Unlock()
	final, err := FreeName(dir, name)
	if err == nil {
		err = os.Rename(tmp.Name(), filepath.Join(dir, final))
	}
	if err != nil {
		os.Remove(tmp.Name())
		log.Printf("upload: %v", err)
		return "", &uploadError{http.StatusInternalServerError, errors.New("cannot write file")}
	}
	return path.Join(relDir, final), nil
}

func readErr(err error) *uploadError {
	var mbe *http.MaxBytesError
	if errors.As(err, &mbe) {
		return &uploadError{http.StatusRequestEntityTooLarge, errTooLarge}
	}
	return &uploadError{http.StatusBadRequest, fmt.Errorf("upload interrupted: %w", err)}
}

// SanitizeName keeps the original file name but strips any directory part,
// control characters and leading dots, and makes sure the extension is one
// the scanner reads. A HEIC with a ".jpg" name keeps its name: the format is
// always sniffed from content.
func SanitizeName(name string, format library.Format) string {
	name = strings.ReplaceAll(name, "\\", "/")
	name = path.Base(name)
	name = strings.Map(func(r rune) rune {
		if r == utf8.RuneError || unicode.IsControl(r) || r == '/' {
			return -1
		}
		return r
	}, name)
	name = strings.TrimLeft(strings.TrimSpace(name), ".")
	if name == "" || name == "." {
		name = "upload"
	}
	if !library.AcceptedExt(name) {
		name += format.Ext()
	}
	// Keep well under the usual 255-byte file name limit, leaving room for
	// a collision suffix.
	if len(name) > 200 {
		ext := path.Ext(name)
		stem := name[:len(name)-len(ext)]
		for len(stem)+len(ext) > 200 {
			_, size := utf8.DecodeLastRuneInString(stem)
			stem = stem[:len(stem)-size]
		}
		name = stem + ext
	}
	return name
}

// FreeName returns name, or name with "-1", "-2", … before the extension,
// whichever does not exist yet in dir. Callers must hold a lock so two
// uploads cannot pick the same name. Hard links would make this atomic but
// exFAT/FAT USB drives do not support them.
func FreeName(dir, name string) (string, error) {
	ext := path.Ext(name)
	stem := strings.TrimSuffix(name, ext)
	candidate := name
	for i := 1; i < 100000; i++ {
		_, err := os.Lstat(filepath.Join(dir, candidate))
		if errors.Is(err, os.ErrNotExist) {
			return candidate, nil
		}
		if err != nil {
			return "", err
		}
		candidate = fmt.Sprintf("%s-%d%s", stem, i, ext)
	}
	return "", errors.New("no free file name")
}
