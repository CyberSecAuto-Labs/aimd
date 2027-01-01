package history

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"time"
)

// leftoverAge is how old one of git's lock files is when nobody can be using it any
// more. In a store, git holds them for a moment.
const leftoverAge = 10 * time.Second

// ClearLeftovers removes lock files that a killed git has left behind: with one of
// them there, git would refuse to save or push for good. It waits for those that may
// still be in use. The caller must hold the lock of the store.
func (s *Store) ClearLeftovers() error {
	for {
		recent, err := s.clearOld()
		if err != nil {
			return fmt.Errorf("clearing up after an interrupted git: %w", err)
		}
		if !recent {
			return nil
		}
		time.Sleep(100 * time.Millisecond)
	}
}

// clearOld reports whether there are lock files that it left alone.
func (s *Store) clearOld() (recent bool, err error) {
	gitDir := filepath.Join(s.dir, ".git")
	look := func(path string) error {
		fi, err := os.Lstat(path)
		if errors.Is(err, fs.ErrNotExist) {
			return nil
		}
		if err != nil {
			return err //nolint:wrapcheck // wrapped by ClearLeftovers
		}
		if fi.IsDir() {
			return nil // not made by git
		}
		// Abs, because the clock may have been set back.
		if time.Since(fi.ModTime()).Abs() < leftoverAge {
			recent = true
			return nil
		}
		if err := os.Remove(path); !errors.Is(err, fs.ErrNotExist) {
			return err //nolint:wrapcheck // wrapped by ClearLeftovers
		}
		return nil
	}
	// By name: aimd's own locks are next to these.
	for _, name := range []string{"index.lock", "HEAD.lock", "packed-refs.lock"} {
		if err := look(filepath.Join(gitDir, name)); err != nil {
			return false, err
		}
	}
	// The name of a branch cannot end in .lock.
	err = filepath.WalkDir(filepath.Join(gitDir, "refs"), func(path string, d fs.DirEntry, err error) error {
		if errors.Is(err, fs.ErrNotExist) {
			return nil
		}
		if err != nil || d.IsDir() || !strings.HasSuffix(path, ".lock") {
			return err
		}
		return look(path)
	})
	return recent, err //nolint:wrapcheck // wrapped by ClearLeftovers
}
