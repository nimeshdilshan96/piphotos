package library

import (
	"encoding/base64"
	"errors"
	"path"
	"strings"
)

// ErrBadPath is returned for an id or relative path that is malformed or
// would escape the photos folder.
var ErrBadPath = errors.New("invalid photo path")

// EncodeID turns a slash-separated path relative to the photos folder into a
// URL-safe photo id.
func EncodeID(rel string) string {
	return base64.RawURLEncoding.EncodeToString([]byte(rel))
}

// DecodeID reverses EncodeID and rejects any path that is not a clean,
// relative path inside the photos folder.
func DecodeID(id string) (string, error) {
	if id == "" || len(id) > 4096 {
		return "", ErrBadPath
	}
	b, err := base64.RawURLEncoding.DecodeString(id)
	if err != nil {
		return "", ErrBadPath
	}
	rel := string(b)
	if err := CheckRel(rel); err != nil {
		return "", err
	}
	return rel, nil
}

// CheckRel validates a slash-separated relative path: no absolute paths, no
// ".." segments, no NUL or backslashes, and already in clean form.
func CheckRel(rel string) error {
	switch {
	case rel == "", rel == ".":
		return ErrBadPath
	case strings.ContainsAny(rel, "\x00\\"):
		return ErrBadPath
	case path.IsAbs(rel), strings.HasPrefix(rel, "/"):
		return ErrBadPath
	case path.Clean(rel) != rel:
		return ErrBadPath
	case rel == "..", strings.HasPrefix(rel, "../"):
		return ErrBadPath
	}
	return nil
}
