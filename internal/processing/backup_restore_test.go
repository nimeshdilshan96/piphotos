package processing

import (
	"database/sql"
	"errors"
	"net/url"
	"os"
	"path/filepath"
	"testing"
	"time"

	"piphotos/internal/library"
	"piphotos/internal/testutil"
)

func TestBackupMountGuard(t *testing.T) {
	s, _ := testIndex(t)
	ctx := t.Context()
	mountDir := t.TempDir()
	backupDir := filepath.Join(mountDir, "piphotos-backup")
	if err := os.Mkdir(backupDir, 0o700); err != nil {
		t.Fatal(err)
	}
	s.cfg.Mount = mountDir
	s.cfg.Backup = backupDir
	s.mount = func() bool { return false }

	if err := s.backup(ctx, false); err == nil || err.Error() != "backup_destination_unavailable" {
		t.Fatalf("expected backup_destination_unavailable when unmounted, got %v", err)
	}
	if _, err := os.Stat(filepath.Join(backupDir, backupFilename)); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("backup file created while unmounted: %v", err)
	}

	s.mount = func() bool { return true }
	if err := s.backup(ctx, false); err != nil {
		t.Fatalf("backup while mounted: %v", err)
	}
	if _, err := os.Stat(filepath.Join(backupDir, backupFilename)); err != nil {
		t.Fatalf("missing backup file after mounted backup: %v", err)
	}

	outsideDir := filepath.Join(t.TempDir(), "outside-backup")
	if err := os.Mkdir(outsideDir, 0o700); err != nil {
		t.Fatal(err)
	}
	s.cfg.Backup = outsideDir
	s.mount = func() bool { return false }
	if err := s.backup(ctx, false); err != nil {
		t.Fatalf("backup outside mount should not require mount: %v", err)
	}
}

func TestManualBackupControlFile(t *testing.T) {
	s, _ := testIndex(t)
	ctx := t.Context()
	backupDir := filepath.Join(t.TempDir(), "backup")
	if err := os.Mkdir(backupDir, 0o700); err != nil {
		t.Fatal(err)
	}
	s.cfg.Backup = backupDir

	trigger := filepath.Join(s.cfg.State, "backup-now")
	if err := os.WriteFile(trigger, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	runNow, backupNow := s.localRequests(ctx, time.Now())
	if runNow || !backupNow {
		t.Fatalf("localRequests = (%v, %v), want (false, true)", runNow, backupNow)
	}
	if _, err := os.Lstat(trigger); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("backup-now file was not consumed: %v", err)
	}

	s.runManualBackup(ctx)
	if _, err := os.Stat(filepath.Join(backupDir, backupFilename)); err != nil {
		t.Fatalf("manual backup file missing: %v", err)
	}
	st := s.Status(ctx)
	if !st.BackupConfigured || st.BackupAt == nil || st.Degraded {
		t.Fatalf("unexpected status after manual backup: %+v", st)
	}

	if err := os.Chmod(backupDir, 0o755); err != nil {
		t.Fatal(err)
	}
	s.runManualBackup(ctx)
	if !s.Status(ctx).Degraded {
		t.Fatal("expected degraded status when backup directory has 0755 permissions")
	}

	if err := os.Chmod(backupDir, 0o700); err != nil {
		t.Fatal(err)
	}
	s.runManualBackup(ctx)
	if s.Status(ctx).Degraded {
		t.Fatal("expected degraded status to clear after successful manual backup")
	}

	s.cfg.Backup = ""
	s.runManualBackup(ctx)
	if s.Status(ctx).Degraded {
		t.Fatal("unconfigured backup-now should not degrade service")
	}
}

func TestRestoreStateRoundTripAndGuards(t *testing.T) {
	s, root := testIndex(t)
	ctx := t.Context()
	if err := s.initializeSource(ctx); err != nil {
		t.Fatal(err)
	}
	at := time.Now()
	p := makePhoto(t, s, root, "sample.jpg", testutil.JPEG(t, testutil.Landscape(40, 24), 1, "2022:12:06 10:11:12"))
	runSnapshot(t, s, []*library.Photo{p}, at, true)
	runSnapshot(t, s, []*library.Photo{p}, at.Add(time.Second), true)
	id := queryCount(t, s, "SELECT id FROM photos")
	if _, err := s.db.write.ExecContext(ctx, "INSERT INTO annotations VALUES(?,1,'manual','','','trees',NULL,'accepted')", id); err != nil {
		t.Fatal(err)
	}
	if _, err := s.db.write.ExecContext(ctx, "INSERT INTO settings VALUES ('committed_value','42')"); err != nil {
		t.Fatal(err)
	}

	backupDir := filepath.Join(t.TempDir(), "backup")
	if err := os.Mkdir(backupDir, 0o700); err != nil {
		t.Fatal(err)
	}
	s.cfg.Backup = backupDir
	if err := s.backup(ctx, true); err != nil {
		t.Fatal(err)
	}
	backupFile := filepath.Join(backupDir, backupFilename)

	restoredState := filepath.Join(t.TempDir(), "restored-state")
	if err := RestoreState(ctx, backupFile, restoredState, root, s.cfg.Cache); err != nil {
		t.Fatalf("RestoreState: %v", err)
	}

	stateInfo, err := os.Lstat(restoredState)
	if err != nil || stateInfo.Mode().Perm() != 0o700 {
		t.Fatalf("restored state dir mode: %v %v", stateInfo, err)
	}
	dbPath := filepath.Join(restoredState, "library.db")
	dbInfo, err := os.Lstat(dbPath)
	if err != nil || dbInfo.Mode().Perm() != 0o600 {
		t.Fatalf("restored library.db mode: %v %v", dbInfo, err)
	}
	for _, suffix := range []string{"-wal", "-shm"} {
		if _, err := os.Lstat(dbPath + suffix); !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("unexpected journal file %s: %v", suffix, err)
		}
	}

	restoredDB, err := openStore(ctx, restoredState, root, s.cfg.Cache, "")
	if err != nil {
		t.Fatalf("openStore on restored state: %v", err)
	}
	defer func() {
		restoredDB.read.Close()
		restoredDB.write.Close()
	}()
	var gotVal string
	if err := restoredDB.read.QueryRowContext(ctx, "SELECT value FROM settings WHERE key='committed_value'").Scan(&gotVal); err != nil || gotVal != "42" {
		t.Fatalf("restored committed_value = %q, %v", gotVal, err)
	}
	var photoCount, manualCount int
	if err := restoredDB.read.QueryRowContext(ctx, "SELECT count(*) FROM photos WHERE missing_at IS NULL").Scan(&photoCount); err != nil || photoCount != 1 {
		t.Fatalf("restored photo count = %d, %v", photoCount, err)
	}
	if err := restoredDB.read.QueryRowContext(ctx, "SELECT count(*) FROM annotations WHERE origin='manual' AND value='trees'").Scan(&manualCount); err != nil || manualCount != 1 {
		t.Fatalf("restored manual annotation count = %d, %v", manualCount, err)
	}

	// Refuse overwriting existing library.db.
	if err := RestoreState(ctx, backupFile, restoredState, root, s.cfg.Cache); err == nil || err.Error() != "state_already_exists" {
		t.Fatalf("expected state_already_exists for existing db, got %v", err)
	}

	// Refuse when a stray WAL file exists in an otherwise empty 0700 directory.
	walDir := filepath.Join(t.TempDir(), "wal-state")
	if err := os.Mkdir(walDir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(walDir, "library.db-wal"), []byte("wal"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := RestoreState(ctx, backupFile, walDir, root, s.cfg.Cache); err == nil || err.Error() != "state_already_exists" {
		t.Fatalf("expected state_already_exists for stray wal, got %v", err)
	}

	// Refuse insecure existing directory permissions.
	insecureDir := filepath.Join(t.TempDir(), "insecure-state")
	if err := os.Mkdir(insecureDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := RestoreState(ctx, backupFile, insecureDir, root, s.cfg.Cache); err == nil || err.Error() != "insecure_state_directory" {
		t.Fatalf("expected insecure_state_directory, got %v", err)
	}

	// Refuse corrupted backup without creating the target directory.
	corruptFile := filepath.Join(t.TempDir(), "corrupt.db")
	if err := os.WriteFile(corruptFile, []byte("not a sqlite file"), 0o600); err != nil {
		t.Fatal(err)
	}
	uncreatedState := filepath.Join(t.TempDir(), "should-not-exist")
	if err := RestoreState(ctx, corruptFile, uncreatedState, root, s.cfg.Cache); err == nil {
		t.Fatal("expected error for corrupted backup")
	}
	if _, err := os.Stat(uncreatedState); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("corrupted backup created target directory: %v", err)
	}

	// Refuse state directory overlapping photos or cache.
	if err := RestoreState(ctx, backupFile, filepath.Join(root, "state"), root, s.cfg.Cache); err == nil || err.Error() != "invalid_state_directory" {
		t.Fatalf("expected invalid_state_directory inside root, got %v", err)
	}
	if err := RestoreState(ctx, backupFile, filepath.Join(s.cfg.Cache, "state"), root, s.cfg.Cache); err == nil || err.Error() != "invalid_state_directory" {
		t.Fatalf("expected invalid_state_directory inside cache, got %v", err)
	}

	// Refuse wrong user_version.
	wrongVerFile := filepath.Join(t.TempDir(), "wrong-version.db")
	createSQLiteFixture(t, wrongVerFile, "CREATE TABLE t(x INT); PRAGMA user_version=99;")
	if err := RestoreState(ctx, wrongVerFile, filepath.Join(t.TempDir(), "s1"), root, s.cfg.Cache); err == nil || err.Error() != "unknown_database_version" {
		t.Fatalf("expected unknown_database_version, got %v", err)
	}

	// Refuse missing schema tables.
	missingTablesFile := filepath.Join(t.TempDir(), "missing-tables.db")
	createSQLiteFixture(t, missingTablesFile, "CREATE TABLE settings(key TEXT PRIMARY KEY, value TEXT NOT NULL); PRAGMA user_version=1;")
	if err := RestoreState(ctx, missingTablesFile, filepath.Join(t.TempDir(), "s2"), root, s.cfg.Cache); err == nil || err.Error() != "invalid_backup_schema" {
		t.Fatalf("expected invalid_backup_schema, got %v", err)
	}
}

func createSQLiteFixture(t *testing.T, path, sqlText string) {
	t.Helper()
	uri := url.URL{Scheme: "file", Path: path}
	db, err := sql.Open("sqlite", uri.String())
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.ExecContext(t.Context(), sqlText); err != nil {
		db.Close()
		t.Fatal(err)
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
}
