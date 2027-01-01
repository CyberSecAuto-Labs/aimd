package cmd

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"

	"github.com/CyberSecAuto-Labs/aimd/internal/home"
)

// tightenPrivateDirs removes other users' access to aimd's folder and the store
// inside it, repairing folders that an earlier version created with the default mode. A
// store kept elsewhere through --store is the user's to manage and is left alone.
func tightenPrivateDirs(storeDir string) error {
	aimdDir, err := home.Dir()
	if err != nil {
		return nil //nolint:nilerr // no such folder, so nothing to protect
	}
	if filepath.Dir(filepath.Clean(storeDir)) != aimdDir {
		return nil
	}
	for _, dir := range []string{aimdDir, storeDir} {
		fi, err := os.Stat(dir)
		if errors.Is(err, os.ErrNotExist) {
			continue
		}
		if err != nil {
			return fmt.Errorf("checking permissions of %s: %w", dir, err)
		}
		if fi.Mode().Perm()&0o077 == 0 {
			continue
		}
		if err := os.Chmod(dir, 0o700); err != nil { //nolint:gosec // a directory needs the execute bit
			return fmt.Errorf("making %s private: %w", dir, err)
		}
	}
	return nil
}
