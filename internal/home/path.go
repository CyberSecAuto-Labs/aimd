package home

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
)

// Abs returns path as an absolute one without "..". The system goes up from where a
// symlink leads, not from the folder the symlink is in, which filepath.Abs assumes. A
// symlink that nothing goes up from stays as it is.
func Abs(path string) (string, error) {
	if path == "" {
		return "", errors.New("the path is empty")
	}
	if !filepath.IsAbs(path) {
		dir, err := os.Getwd()
		if err != nil {
			return "", fmt.Errorf("finding the current folder: %w", err)
		}
		path = dir + "/" + path
	}
	at := "/"
	for _, name := range strings.Split(path, "/") {
		if name != ".." {
			at = filepath.Join(at, name)
			continue
		}
		to, err := filepath.EvalSymlinks(at)
		if errors.Is(err, fs.ErrNotExist) {
			to, err = at, nil // nothing is there, so nothing leads elsewhere
		}
		if err != nil {
			return "", fmt.Errorf("finding %s: %w", path, err)
		}
		at = filepath.Dir(to)
	}
	return at, nil
}
