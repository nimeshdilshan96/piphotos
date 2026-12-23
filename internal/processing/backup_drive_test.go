package processing

import (
	"context"
	"os"
	"path/filepath"
	"runtime"
	"testing"
)

func TestBackupDriveStatus(t *testing.T) {
	ctx := context.Background()
	s, _ := testIndex(t)

	// Unconfigured BackupMount leaves BackupDrive nil.
	st := s.Status(ctx)
	if st.BackupDrive != nil {
		t.Fatalf("expected nil BackupDrive when unconfigured, got %+v", st.BackupDrive)
	}

	// Non-existent BackupMount reports Mounted=false without degrading the service.
	missing := filepath.Join(t.TempDir(), "nas_disk2")
	s.cfg.BackupMount = missing
	st = s.Status(ctx)
	if st.BackupDrive == nil {
		t.Fatalf("expected BackupDrive for missing mount")
	}
	if st.BackupDrive.Name != "nas_disk2" {
		t.Fatalf("BackupDrive.Name = %q, want %q", st.BackupDrive.Name, "nas_disk2")
	}
	if st.BackupDrive.Mounted {
		t.Fatalf("expected Mounted=false for missing mount")
	}
	if st.Degraded {
		t.Fatalf("missing BackupMount must not mark service degraded")
	}

	// Write a mirror-status.json and verify it is parsed regardless of mount state.
	raw := `{"status":"ok","completedAt":"2026-12-23T04:15:00Z","filesTransferred":12,"bytesTransferred":34567,"durationSec":9}`
	if err := os.WriteFile(filepath.Join(s.cfg.State, "mirror-status.json"), []byte(raw), 0o644); err != nil {
		t.Fatalf("write mirror-status.json: %v", err)
	}
	st = s.Status(ctx)
	if st.BackupDrive.Mirror == nil || st.BackupDrive.Mirror.Status != "ok" || st.BackupDrive.Mirror.FilesTransferred != 12 || st.BackupDrive.Mirror.BytesTransferred != 34567 || st.BackupDrive.Mirror.DurationSec != 9 {
		t.Fatalf("unexpected Mirror status: %+v", st.BackupDrive.Mirror)
	}

	// On non-Linux, a real directory satisfies isMountPoint and populates disk space.
	if runtime.GOOS != "linux" {
		dir := filepath.Join(t.TempDir(), "nas_disk2")
		if err := os.Mkdir(dir, 0o755); err != nil {
			t.Fatalf("mkdir: %v", err)
		}
		s.cfg.BackupMount = dir
		st = s.Status(ctx)
		if st.BackupDrive == nil || !st.BackupDrive.Mounted {
			t.Fatalf("expected Mounted=true for existing dir on %s: %+v", runtime.GOOS, st.BackupDrive)
		}
		if st.BackupDrive.TotalBytes == 0 {
			t.Fatalf("expected TotalBytes > 0 for mounted backup drive")
		}
		if st.Degraded {
			t.Fatalf("unexpected Degraded=true")
		}
	}
}
