package history

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"time"
)

const (
	// leftoverAge is how old one of git's lock files is when nobody can be using it any
	// more, unless that is a git that aimd started. In a store, git holds them for a
	// moment.
	leftoverAge = 10 * time.Second
	// patience is how long to wait for a git that an earlier aimd started.
	patience = 30 * time.Second
)

// ClearLeftovers removes lock files that a killed git has left behind: with one of
// them there, git would refuse to save or push for good. It waits for those that may
// still be in use. The caller must hold the lock of the store.
func (s *Store) ClearLeftovers() error {
	running, err := os.OpenFile(filepath.Join(s.dir, ".git", gitLock), os.O_RDONLY|os.O_CREATE, 0o600)
	if err != nil {
		return fmt.Errorf("clearing up after an interrupted git: %w", err)
	}
	defer func() { _ = running.Close() }()
	deadline := time.Now().Add(patience)
	for {
		// A git of an earlier aimd may still run, whatever the age of its locks.
		err := flock(running, syscall.LOCK_EX|syscall.LOCK_NB)
		alone := err == nil
		if err != nil && !errors.Is(err, syscall.EWOULDBLOCK) {
			return fmt.Errorf("clearing up after an interrupted git: %w", err)
		}
		inUse, err := s.clearOld(alone)
		if err := errors.Join(err, flock(running, syscall.LOCK_UN)); err != nil {
			return fmt.Errorf("clearing up after an interrupted git: %w", err)
		}
		if !inUse {
			return nil
		}
		if time.Now().After(deadline) {
			return errors.New("an earlier git command still works in the store; try again later")
		}
		time.Sleep(100 * time.Millisecond)
	}
}

// clearOld removes old lock files if no git that aimd started is running. It reports
// whether there are lock files that it left alone.
func (s *Store) clearOld(alone bool) (inUse bool, err error) {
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
		if !alone || time.Since(fi.ModTime()).Abs() < leftoverAge {
			inUse = true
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
	// The name of a branch cannot end in .lock. Newer versions of git can keep the
	// branches in reftable instead.
	for _, dir := range []string{"refs", "reftable"} {
		err := filepath.WalkDir(filepath.Join(gitDir, dir), func(path string, d fs.DirEntry, err error) error {
			if errors.Is(err, fs.ErrNotExist) {
				return nil
			}
			if err != nil || d.IsDir() || !strings.HasSuffix(path, ".lock") {
				return err
			}
			return look(path)
		})
		if err != nil {
			return false, err //nolint:wrapcheck // wrapped by ClearLeftovers
		}
	}
	return inUse, nil
}
