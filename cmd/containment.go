package cmd

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"unicode"
)

// pathEscapesRoot reports whether relPath climbs above its root with "..".
// Commands that join a relative path onto a trusted root call this before any
// filesystem mutation so a "../" target can never reach outside that root. The
// path is normalised first so an embedded "foo/../.." from an untrusted source
// is caught too.
func pathEscapesRoot(relPath string) bool {
	relPath = filepath.Clean(relPath)
	return relPath == ".." || strings.HasPrefix(relPath, ".."+string(os.PathSeparator))
}

// checkTrackedPath returns an error unless relPath can safely name a tracked file
// inside a project. Paths read from the registry were written by some machine
// that can push to the store, so every command checks them before using them.
func checkTrackedPath(relPath string) error {
	switch {
	case relPath == "" || filepath.Clean(relPath) == ".":
		return errors.New("empty path — skipping")
	case filepath.IsAbs(relPath), pathEscapesRoot(relPath):
		return fmt.Errorf("%s is outside the project root — skipping", relPath)
	case hasVCSComponent(relPath):
		return fmt.Errorf("%s is inside a version-control directory — skipping", relPath)
	case strings.ContainsFunc(relPath, unicode.IsControl):
		return fmt.Errorf("%q contains a control character — skipping", relPath)
	}
	return nil
}

// checkProjectParents returns an error if a directory between root and relPath is
// a symlink, which would place the file somewhere other than its path says.
func checkProjectParents(root, relPath string) error {
	dir := root
	parent := filepath.Dir(filepath.Clean(relPath))
	if parent == "." {
		return nil
	}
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
			return fmt.Errorf("%s is reached through %s, which is not a real directory — skipping", relPath, dir)
		}
	}
	return nil
}
