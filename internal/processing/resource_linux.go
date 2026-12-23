package processing

import (
	"bufio"
	"errors"
	"os"
	"path/filepath"
	"strconv"
	"strings"

	"golang.org/x/sys/unix"
)

func sourceMount(name, root string) (func() bool, error) {
	if name == "" {
		return func() bool { return true }, nil
	}
	mount, err := filepath.Abs(name)
	if err != nil {
		return nil, err
	}
	if resolved, err := absolute(mount); err == nil {
		mount = resolved
	}
	if !inside(mount, root) {
		return nil, errors.New("source_mount_outside_root")
	}
	return func() bool {
		return isMountPoint(mount)
	}, nil
}

func isMountPoint(name string) bool {
	if name == "" {
		return false
	}
	mount, err := filepath.Abs(name)
	if err != nil {
		return false
	}
	if resolved, err := absolute(mount); err == nil {
		mount = resolved
	}
	file, err := os.Open("/proc/self/mountinfo")
	if err != nil {
		return false
	}
	defer file.Close()
	sc := bufio.NewScanner(file)
	for sc.Scan() {
		fields := strings.Fields(sc.Text())
		if len(fields) > 4 && mountField.Replace(fields[4]) == mount {
			return true
		}
	}
	return false
}

var mountField = strings.NewReplacer(`\040`, " ", `\011`, "\t", `\012`, "\n", `\134`, "\\")

func platformPressure() string {
	f, err := os.Open("/proc/meminfo")
	if err == nil {
		defer f.Close()
		sc := bufio.NewScanner(f)
		for sc.Scan() {
			fields := strings.Fields(sc.Text())
			if len(fields) >= 2 && fields[0] == "MemAvailable:" {
				kb, err := strconv.Atoi(fields[1])
				if err == nil && kb < 256<<10 {
					return "low-memory"
				}
				break
			}
		}
	}
	if b, err := os.ReadFile("/sys/fs/cgroup/memory.current"); err == nil {
		if usage, err := strconv.ParseUint(strings.TrimSpace(string(b)), 10, 64); err == nil && usage >= 275<<20 {
			return "low-memory"
		}
	}
	paths, _ := filepath.Glob("/sys/class/thermal/thermal_zone*/temp")
	for _, path := range paths {
		if b, err := os.ReadFile(path); err == nil {
			if t, err := strconv.Atoi(strings.TrimSpace(string(b))); err == nil && t >= 80000 {
				return "thermal-limit"
			}
		}
	}
	return ""
}

func privateStateFS(path string) bool {
	var st unix.Statfs_t
	if err := unix.Statfs(path, &st); err != nil {
		return false
	}
	switch uint32(st.Type) {
	case unix.NFS_SUPER_MAGIC, unix.CIFS_SUPER_MAGIC, unix.SMB2_SUPER_MAGIC, unix.V9FS_MAGIC, unix.FUSE_SUPER_MAGIC:
		return false
	}
	return true
}
