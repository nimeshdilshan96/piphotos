//go:build !linux

package processing

import (
	"errors"
	"os"
)

func sourceMount(name, _ string) (func() bool, error) {
	if name != "" {
		return nil, errors.New("mount_guard_requires_linux")
	}
	return func() bool { return true }, nil
}

func platformPressure() string { return "" }

func privateStateFS(string) bool { return true }

func isMountPoint(name string) bool {
	if name == "" {
		return false
	}
	fi, err := os.Stat(name)
	return err == nil && fi.IsDir()
}
