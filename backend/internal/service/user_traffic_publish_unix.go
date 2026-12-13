//go:build !windows

package service

import (
	"os"
	"path/filepath"
)

func createTrafficSpoolTemp(dir string) (*os.File, error) {
	return os.CreateTemp(dir, ".traffic-*")
}

// The file is visible after rename even if syncing its directory fails.
func publishTrafficSpoolFile(source, target string) (bool, error) {
	if err := os.Rename(source, target); err != nil {
		return false, err
	}
	dir, err := os.Open(filepath.Dir(target))
	if err != nil {
		return true, err
	}
	defer dir.Close()
	return true, dir.Sync()
}
