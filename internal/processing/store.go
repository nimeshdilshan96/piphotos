package processing

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"strings"

	_ "modernc.org/sqlite"
)

const schema = `
CREATE TABLE settings (key TEXT PRIMARY KEY, value TEXT NOT NULL);
CREATE TABLE photos (
 id INTEGER PRIMARY KEY,
 path TEXT NOT NULL UNIQUE,
 album TEXT NOT NULL,
 size INTEGER NOT NULL,
 mtime_ns INTEGER NOT NULL,
 revision INTEGER NOT NULL,
 format TEXT NOT NULL,
 width INTEGER NOT NULL,
 height INTEGER NOT NULL,
 taken_ns INTEGER NOT NULL,
 time_source TEXT NOT NULL,
 utc_offset INTEGER,
 observed_at INTEGER NOT NULL,
 missing_at INTEGER
);
CREATE INDEX photos_album_taken ON photos(album,taken_ns) WHERE missing_at IS NULL;
CREATE INDEX photos_size ON photos(size) WHERE missing_at IS NULL;
CREATE TABLE observations (path TEXT PRIMARY KEY, size INTEGER NOT NULL, mtime_ns INTEGER NOT NULL, scan INTEGER NOT NULL);
CREATE TABLE places (
 version TEXT NOT NULL,
 id TEXT NOT NULL,
 country TEXT NOT NULL,
 label TEXT NOT NULL,
 latitude REAL,
 longitude REAL,
 method TEXT NOT NULL,
 PRIMARY KEY(version,id)
);
CREATE TABLE locations (
 photo INTEGER NOT NULL REFERENCES photos(id) ON DELETE CASCADE,
 revision INTEGER NOT NULL,
 gps_state TEXT NOT NULL,
 latitude REAL,
 longitude REAL,
 extraction_version TEXT NOT NULL,
 dataset_version TEXT,
 place TEXT,
 resolution TEXT NOT NULL,
 PRIMARY KEY(photo, revision),
 FOREIGN KEY(dataset_version,place) REFERENCES places(version,id)
);
CREATE INDEX locations_place ON locations(dataset_version,place);
CREATE TABLE fingerprints (
 photo INTEGER NOT NULL REFERENCES photos(id) ON DELETE CASCADE,
 revision INTEGER NOT NULL,
 version TEXT NOT NULL,
 digest BLOB,
 perceptual TEXT,
 PRIMARY KEY(photo,revision,version)
);
CREATE INDEX fingerprints_digest ON fingerprints(digest) WHERE digest IS NOT NULL;
CREATE TABLE duplicates (
 photo INTEGER NOT NULL REFERENCES photos(id) ON DELETE CASCADE,
 revision INTEGER NOT NULL,
 candidate INTEGER NOT NULL REFERENCES photos(id) ON DELETE CASCADE,
 candidate_revision INTEGER NOT NULL,
 method TEXT NOT NULL,
 PRIMARY KEY(photo,revision,candidate,candidate_revision,method)
);
CREATE TABLE annotations (
 photo INTEGER NOT NULL REFERENCES photos(id) ON DELETE CASCADE,
 revision INTEGER NOT NULL,
 origin TEXT NOT NULL,
 model TEXT NOT NULL,
 vocabulary TEXT NOT NULL,
 value TEXT NOT NULL,
 confidence REAL,
 decision TEXT,
 PRIMARY KEY(photo,revision,origin,model,value)
);
CREATE INDEX annotations_value ON annotations(value);
CREATE TABLE migrations (version INTEGER PRIMARY KEY, applied_at INTEGER NOT NULL);
INSERT INTO migrations VALUES(1,unixepoch());
CREATE TABLE jobs (
 id INTEGER PRIMARY KEY,
 type TEXT NOT NULL,
 photo INTEGER NOT NULL REFERENCES photos(id) ON DELETE CASCADE,
 revision INTEGER NOT NULL,
 version TEXT NOT NULL,
 status TEXT NOT NULL CHECK(status IN ('queued','running','completed','retry','blocked','failed')),
 priority INTEGER NOT NULL,
 attempts INTEGER NOT NULL DEFAULT 0,
 enqueued_at INTEGER NOT NULL,
 available_at INTEGER NOT NULL,
 lease_until INTEGER,
 token TEXT,
 error_code TEXT,
 finished_at INTEGER,
 UNIQUE(type, photo, revision, version)
);
CREATE INDEX jobs_claim ON jobs(type,status,available_at,priority);
CREATE INDEX jobs_recent ON jobs(finished_at,status);
CREATE TABLE runs (
 date TEXT PRIMARY KEY,
 start_at INTEGER NOT NULL,
 end_at INTEGER NOT NULL,
 maintenance_at INTEGER,
 completed INTEGER NOT NULL DEFAULT 0,
 failed INTEGER NOT NULL DEFAULT 0
);
PRAGMA user_version=1;
` + graphViews

const schemaV2 = `
CREATE TABLE people (
 id INTEGER PRIMARY KEY,
 name TEXT,
 cover_face INTEGER,
 created_at INTEGER NOT NULL
);
CREATE TABLE faces (
 id INTEGER PRIMARY KEY,
 photo INTEGER NOT NULL REFERENCES photos(id) ON DELETE CASCADE,
 revision INTEGER NOT NULL,
 model TEXT NOT NULL,
 x REAL NOT NULL,
 y REAL NOT NULL,
 w REAL NOT NULL,
 h REAL NOT NULL,
 quality REAL NOT NULL,
 embedding BLOB,
 person INTEGER REFERENCES people(id) ON DELETE SET NULL,
 status TEXT NOT NULL DEFAULT 'suggested' CHECK(status IN ('suggested','confirmed','excluded')),
 UNIQUE(photo,revision,model,x,y,w,h)
);
CREATE INDEX faces_person ON faces(person) WHERE status<>'excluded';
CREATE INDEX faces_photo ON faces(photo,revision);
CREATE TABLE face_rejections (
 face INTEGER NOT NULL REFERENCES faces(id) ON DELETE CASCADE,
 person INTEGER NOT NULL REFERENCES people(id) ON DELETE CASCADE,
 PRIMARY KEY(face,person)
);
CREATE TABLE people_purges (
 id INTEGER PRIMARY KEY,
 purged_at INTEGER NOT NULL,
 scope TEXT NOT NULL
);
INSERT OR IGNORE INTO migrations VALUES(2,unixepoch());
PRAGMA user_version=2;
`

type store struct{ write, read *sql.DB }

func openStore(ctx context.Context, state, root, cache, backup string) (*store, error) {
	root, err := filepath.EvalSymlinks(root)
	if err != nil {
		return nil, err
	}
	cache, err = filepath.EvalSymlinks(cache)
	if err != nil {
		return nil, err
	}
	state, err = resolveDirectory(state)
	if err != nil || overlaps(state, root) || overlaps(state, cache) {
		return nil, fmt.Errorf("invalid_state_directory")
	}
	if backup != "" {
		backup, err = resolveDirectory(backup)
		if err != nil || overlaps(backup, root) || overlaps(backup, cache) || overlaps(backup, state) {
			return nil, fmt.Errorf("invalid_backup_directory")
		}
	}
	if err := os.MkdirAll(state, 0o700); err != nil {
		return nil, err
	}
	info, err := os.Lstat(state)
	if err != nil || !info.IsDir() || info.Mode().Perm() != 0o700 || !privateStateFS(state) {
		return nil, fmt.Errorf("insecure_state_directory")
	}
	dbPath := filepath.Join(state, "library.db")
	for _, suffix := range []string{"", "-wal", "-shm"} {
		info, err := os.Lstat(dbPath + suffix)
		if err == nil && !info.Mode().IsRegular() {
			return nil, fmt.Errorf("unsafe_database_file")
		}
		if err != nil && !errors.Is(err, os.ErrNotExist) {
			return nil, err
		}
	}
	f, err := os.OpenFile(dbPath, os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		return nil, err
	}
	if err := f.Close(); err != nil {
		return nil, err
	}
	dsn := url.URL{Scheme: "file", Path: dbPath}
	w, err := sql.Open("sqlite", dsn.String()+"?_pragma=busy_timeout(500)&_pragma=foreign_keys(1)&_pragma=synchronous(FULL)&_pragma=cache_size(-2048)")
	if err != nil {
		return nil, err
	}
	w.SetMaxOpenConns(1)
	closeWrite := true
	defer func() {
		if closeWrite {
			w.Close()
		}
	}()
	var version int
	if err := w.QueryRowContext(ctx, "PRAGMA user_version").Scan(&version); err != nil {
		return nil, err
	}
	switch version {
	case 0:
		if err := transaction(ctx, w, func(tx *sql.Tx) error {
			if _, err := tx.ExecContext(ctx, schema); err != nil {
				return err
			}
			_, err := tx.ExecContext(ctx, schemaV2)
			return err
		}); err != nil {
			return nil, err
		}
	case 1:
		if err := transaction(ctx, w, func(tx *sql.Tx) error {
			_, err := tx.ExecContext(ctx, schemaV2)
			return err
		}); err != nil {
			return nil, err
		}
	case 2:
	default:
		return nil, fmt.Errorf("unknown_database_version")
	}
	var mode string
	if err := w.QueryRowContext(ctx, "PRAGMA journal_mode=WAL").Scan(&mode); err != nil {
		return nil, err
	}
	if mode != "wal" {
		return nil, fmt.Errorf("wal_unavailable")
	}
	r, err := sql.Open("sqlite", dsn.String()+"?mode=ro&_pragma=busy_timeout(250)&_pragma=query_only(1)&_pragma=cache_size(-1024)")
	if err != nil {
		return nil, err
	}
	r.SetMaxOpenConns(2)
	if err := r.PingContext(ctx); err != nil {
		r.Close()
		return nil, err
	}
	closeWrite = false
	return &store{w, r}, nil
}

func resolveDirectory(path string) (string, error) {
	abs, err := filepath.Abs(path)
	if err != nil {
		return "", err
	}
	resolved, err := filepath.EvalSymlinks(abs)
	if errors.Is(err, os.ErrNotExist) && filepath.Dir(abs) != abs {
		parent, err := resolveDirectory(filepath.Dir(abs))
		if err != nil {
			return "", err
		}
		if _, err := os.Lstat(abs); !errors.Is(err, os.ErrNotExist) {
			return "", fmt.Errorf("unresolved_directory")
		}
		return filepath.Join(parent, filepath.Base(abs)), nil
	}
	return resolved, err
}

func overlaps(a, b string) bool { return inside(a, b) || inside(b, a) }

func inside(root, path string) bool {
	rel, err := filepath.Rel(root, path)
	return err == nil && rel != ".." && !strings.HasPrefix(rel, ".."+string(os.PathSeparator)) && !filepath.IsAbs(rel)
}

func transaction(ctx context.Context, db *sql.DB, apply func(*sql.Tx) error) error {
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if err := apply(tx); err != nil {
		return err
	}
	return tx.Commit()
}
