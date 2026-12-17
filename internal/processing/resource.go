package processing

import (
	"fmt"
	"golang.org/x/sys/unix"
)

type Volume struct {
	Name       string `json:"volume"`
	FreeBytes  uint64 `json:"freeBytes"`
	TotalBytes uint64 `json:"totalBytes"`
}

func volume(name, path string) (Volume, error) {
	var st unix.Statfs_t
	if err := unix.Statfs(path, &st); err != nil {
		return Volume{}, err
	}
	size := uint64(st.Bsize)
	return Volume{Name: name, FreeBytes: uint64(st.Bavail) * size, TotalBytes: uint64(st.Blocks) * size}, nil
}

// A known mount point already guards the containing filesystem. Its device
// number can change on reconnect. Unmanaged sources use both inode and device.
func sourceIdentity(path string, mounted bool) (string, error) {
	var st unix.Stat_t
	if err := unix.Stat(path, &st); err != nil {
		return "", err
	}
	if !mounted {
		return fmt.Sprintf("%d:%d", st.Dev, st.Ino), nil
	}
	return fmt.Sprintf("mount:%d", st.Ino), nil
}
