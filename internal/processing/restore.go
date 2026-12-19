package processing

import (
	"context"
	"database/sql"
	"errors"
	"net/url"
	"os"
	"path/filepath"
)

// RestoreState validates a SQLite state snapshot and writes a clean library.db
// into an empty or new private state directory without overwriting existing state.
func RestoreState(ctx context.Context, backupFile, stateDir, root, cache string) error {
	if backupFile == "" {
		return errors.New("backup_file_required")
	}
	if stateDir == "" {
		return errors.New("invalid_state_directory")
	}
	absBackup, err := filepath.Abs(backupFile)
	if err != nil {
		return err
	}
	backupDir, err := filepath.EvalSymlinks(filepath.Dir(absBackup))
	if err != nil {
		return errors.New("backup_file_unavailable")
	}
	resolvedBackup := filepath.Join(backupDir, filepath.Base(absBackup))
	backupInfo, err := os.Lstat(resolvedBackup)
	if err != nil || !backupInfo.Mode().IsRegular() || backupInfo.Size() == 0 {
		return errors.New("backup_file_unavailable")
	}

	state, err := resolveDirectory(stateDir)
	if err != nil {
		return errors.New("invalid_state_directory")
	}
	if root != "" {
		resolvedRoot, err := resolveDirectory(root)
		if err != nil || overlaps(state, resolvedRoot) {
			return errors.New("invalid_state_directory")
		}
	}
	if cache != "" {
		resolvedCache, err := resolveDirectory(cache)
		if err != nil || overlaps(state, resolvedCache) {
			return errors.New("invalid_state_directory")
		}
	}
	if inside(state, resolvedBackup) {
		return errors.New("invalid_backup_path")
	}

	stateExisted := false
	info, err := os.Lstat(state)
	if err == nil {
		if !info.IsDir() || info.Mode().Perm() != 0o700 || !privateStateFS(state) {
			return errors.New("insecure_state_directory")
		}
		stateExisted = true
		dbPath := filepath.Join(state, "library.db")
		for _, suffix := range []string{"", "-wal", "-shm"} {
			if _, err := os.Lstat(dbPath + suffix); err == nil {
				return errors.New("state_already_exists")
			} else if !errors.Is(err, os.ErrNotExist) {
				return err
			}
		}
	} else if !errors.Is(err, os.ErrNotExist) {
		return err
	}

	srcURI := url.URL{Scheme: "file", Path: resolvedBackup}
	src, err := sql.Open("sqlite", srcURI.String()+"?mode=ro&immutable=1")
	if err != nil {
		return err
	}
	defer src.Close()
	if err := verifySnapshot(ctx, src); err != nil {
		return err
	}

	if !stateExisted {
		if err := os.MkdirAll(state, 0o700); err != nil {
			return err
		}
		info, err := os.Lstat(state)
		if err != nil || !info.IsDir() || info.Mode().Perm() != 0o700 || !privateStateFS(state) {
			return errors.New("insecure_state_directory")
		}
	}

	f, err := os.CreateTemp(state, ".piphotos-restore-")
	if err != nil {
		return err
	}
	temp := f.Name()
	defer os.Remove(temp)
	if err := f.Close(); err != nil {
		return err
	}

	if _, err := src.ExecContext(ctx, "VACUUM INTO ?", temp); err != nil {
		return err
	}
	if err := os.Chmod(temp, 0o600); err != nil {
		return err
	}
	if err := syncFile(temp); err != nil {
		return err
	}

	destURI := url.URL{Scheme: "file", Path: temp}
	if err := checkFile(ctx, destURI.String()); err != nil {
		return err
	}
	if err := os.Rename(temp, filepath.Join(state, "library.db")); err != nil {
		return err
	}
	parent, err := os.Open(state)
	if err != nil {
		return err
	}
	defer parent.Close()
	return parent.Sync()
}

func verifySnapshot(ctx context.Context, db *sql.DB) error {
	if err := quickCheck(ctx, db); err != nil {
		return err
	}
	var version int
	if err := db.QueryRowContext(ctx, "PRAGMA user_version").Scan(&version); err != nil {
		return err
	}
	if version != 1 && version != 2 {
		return errors.New("unknown_database_version")
	}
	var tables int
	if err := db.QueryRowContext(ctx, "SELECT count(*) FROM sqlite_master WHERE type='table' AND name IN ('settings','photos','jobs')").Scan(&tables); err != nil {
		return err
	}
	if tables != 3 {
		return errors.New("invalid_backup_schema")
	}
	return nil
}

func syncFile(path string) error {
	f, err := os.OpenFile(path, os.O_RDWR, 0)
	if err != nil {
		return err
	}
	if err := f.Sync(); err != nil {
		_ = f.Close()
		return err
	}
	return f.Close()
}
