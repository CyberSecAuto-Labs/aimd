package store

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
)

// CheckOverlay reports whether the overlay of relPath exists, and returns an error
// if it is anything but a regular file inside real directories. A symlink in the
// store could point at any file on this machine, which aimd would then link into,
// or copy into, the project.
func CheckOverlay(storeDir, projectKey, relPath string) (exists bool, err error) {
	if err := CheckOverlayParents(storeDir, projectKey, relPath); err != nil {
		return false, err
	}
	rel := filepath.Join("repos", projectKey, relPath)

	// A link pulled from the remote is a plain text file on disk, so ask the index
	// for the committed type as well.
	out, err := gitCmd("-C", storeDir, "--literal-pathspecs", "ls-files", "-s", "-z", "--", rel).Output()
	if err != nil {
		return false, fmt.Errorf("inspecting %s in the store: %w", rel, err)
	}
	for _, entry := range strings.Split(string(out), "\x00") {
		if entry != "" && !strings.HasPrefix(entry, "100") {
			return false, notRegular(storeDir, rel)
		}
	}

	fi, err := os.Lstat(filepath.Join(storeDir, rel))
	switch {
	case errors.Is(err, os.ErrNotExist):
		return false, nil
	case err != nil:
		return false, fmt.Errorf("inspecting %s in the store: %w", rel, err)
	case !fi.Mode().IsRegular():
		return false, notRegular(storeDir, rel)
	}
	return true, nil
}

// CheckOverlayParents returns an error if any directory leading to the overlay is
// a symlink or not a directory. Directories that do not exist yet are fine.
func CheckOverlayParents(storeDir, projectKey, relPath string) error {
	dir := storeDir
	parent := filepath.Dir(filepath.Join("repos", projectKey, relPath))
	for _, part := range strings.Split(parent, string(os.PathSeparator)) {
		dir = filepath.Join(dir, part)
		fi, err := os.Lstat(dir)
		if errors.Is(err, os.ErrNotExist) {
			return nil
		}
		if err != nil {
			return fmt.Errorf("inspecting %s: %w", dir, err)
		}
		if !fi.IsDir() {
			rel, _ := filepath.Rel(storeDir, dir)
			return notRegular(storeDir, rel)
		}
	}
	return nil
}

func notRegular(storeDir, rel string) error {
	return fmt.Errorf("refusing to use %s: it is a link or special file in the store, not a regular one; see who changed it with `git -C %s log -- %s`",
		rel, storeDir, rel)
}
