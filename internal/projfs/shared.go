package projfs

import (
	"bytes"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"

	"golang.org/x/sys/unix"
)

var beforeSharedSwap = func() {} // for tests

const sharedTries = 5

// EditShared changes a file that other programs also write, such as
// .git/info/exclude. edit gets the current content, nil when there is no file, and
// returns the new one, nil to delete the file. It may run more than once: if
// somebody else changed the file in between, it runs again on their version.
// stage is a private folder on the same disk.
func EditShared(path, stage string, edit func(old []byte) ([]byte, error)) error {
	for _, dir := range []string{filepath.Dir(path), stage} {
		mode := os.FileMode(0o755)
		if dir == stage {
			mode = 0o700
		}
		if err := os.MkdirAll(dir, mode); err != nil {
			return fmt.Errorf("creating %s: %w", dir, err)
		}
	}
	defer func() { _ = os.Remove(stage) }() // only when empty
	e := &sharedEdit{path: path, stage: stage, edit: edit}
	var err error
	for range sharedTries {
		var done bool
		if done, err = e.try(); done || err != nil {
			break
		}
		err = fmt.Errorf("%s: %w", path, ErrChanging)
	}
	if err != nil {
		return err
	}
	for _, f := range e.kept {
		_ = os.Remove(f)
	}
	return nil
}

type sharedEdit struct {
	path, stage string
	edit        func([]byte) ([]byte, error)
	// put is what this edit last put at path, valid once placed is set.
	placed bool
	put    []byte
	theirs []byte   // a version by somebody else that put displaced
	kept   []string // files holding such versions, removed at the end
}

// try makes one attempt. It returns false when it has to run again.
func (e *sharedEdit) try() (bool, error) {
	base, expect, mode := e.theirs, e.put, os.FileMode(0o644)
	if !e.placed {
		var err error
		if base, mode, err = readShared(e.path); err != nil {
			return false, err
		}
		expect = base
	} else if fi, err := os.Lstat(e.path); err == nil {
		mode = fi.Mode().Perm()
	}
	want, err := e.edit(base)
	if err != nil {
		return false, err
	}
	if same(want, expect) {
		return true, nil
	}

	staged := ""
	if want != nil {
		if staged, err = stageShared(e.stage, want, mode); err != nil {
			return false, err
		}
	}
	beforeSharedSwap()
	displaced, err := placeShared(e.path, e.stage, staged, expect != nil)
	if err != nil {
		if staged != "" {
			_ = os.Remove(staged)
		}
		if errors.Is(err, unix.EEXIST) || errors.Is(err, unix.ENOENT) {
			// Created or deleted by somebody else. What they displaced is kept.
			if e.placed {
				return false, e.giveUp()
			}
			return false, nil
		}
		return false, fmt.Errorf("changing %s: %w", e.path, err)
	}
	if err := flushFolder(filepath.Dir(e.path)); err != nil {
		return false, err
	}
	if displaced == "" {
		return true, nil
	}
	got, _, err := readShared(displaced)
	if err != nil {
		return false, fmt.Errorf("%s was replaced by something else, now at %s: %w", e.path, displaced, err)
	}
	e.kept = append(e.kept, displaced)
	if same(got, expect) {
		return true, nil
	}
	if e.placed {
		return false, e.giveUp()
	}
	e.placed, e.put, e.theirs = true, want, got
	return false, nil
}

func (e *sharedEdit) giveUp() error {
	return fmt.Errorf("another program keeps changing %s; its other versions are in %s", e.path, e.stage)
}

func same(a, b []byte) bool { return (a == nil) == (b == nil) && bytes.Equal(a, b) }

// readShared returns a file's content, nil when it is missing, and its mode.
func readShared(path string) ([]byte, os.FileMode, error) {
	f, err := os.OpenFile(path, os.O_RDONLY|unix.O_NOFOLLOW|unix.O_NONBLOCK, 0)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, 0o644, nil
	}
	if errors.Is(err, unix.ELOOP) {
		return nil, 0, fmt.Errorf("%s is a symlink; aimd does not change it", path)
	}
	if err != nil {
		return nil, 0, fmt.Errorf("opening %s: %w", path, err)
	}
	defer func() { _ = f.Close() }()
	fi, err := f.Stat()
	if err != nil {
		return nil, 0, fmt.Errorf("checking %s: %w", path, err)
	}
	if !fi.Mode().IsRegular() {
		return nil, 0, fmt.Errorf("%s: %w", path, ErrNotFile)
	}
	var buf bytes.Buffer
	if _, err := buf.ReadFrom(f); err != nil {
		return nil, 0, fmt.Errorf("reading %s: %w", path, err)
	}
	return append([]byte{}, buf.Bytes()...), fi.Mode().Perm(), nil
}

func stageShared(stage string, b []byte, mode os.FileMode) (string, error) {
	f, err := os.CreateTemp(stage, "shared-*")
	if err != nil {
		return "", fmt.Errorf("preparing the change: %w", err)
	}
	_, err = f.Write(b)
	if err = errors.Join(err, f.Chmod(mode), f.Sync(), f.Close()); err != nil {
		_ = os.Remove(f.Name())
		return "", fmt.Errorf("preparing the change: %w", err)
	}
	return f.Name(), nil
}

// placeShared puts staged at path, or only takes path away when staged is "". It
// returns where the file that was there is now.
func placeShared(path, stage, staged string, exists bool) (displaced string, err error) {
	switch {
	case !exists:
		return "", moveNew(unix.AT_FDCWD, staged, unix.AT_FDCWD, path)
	case staged != "":
		return staged, exchange(unix.AT_FDCWD, staged, unix.AT_FDCWD, path)
	default:
		away := filepath.Join(stage, "shared-old-"+randomID())
		return away, moveNew(unix.AT_FDCWD, path, unix.AT_FDCWD, away)
	}
}

func flushFolder(path string) error {
	f, err := os.Open(path)
	if err != nil {
		return fmt.Errorf("opening %s: %w", path, err)
	}
	defer func() { _ = f.Close() }()
	return flush(f)
}
