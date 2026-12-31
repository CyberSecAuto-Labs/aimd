package engine

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
)

// KeepMine continues with this machine's files after a push found unknown saves, and
// pushes. told are the projects the user knows to differ: if there are others by
// now, nothing happens.
func (e *Engine) KeepMine(told []string) (Report, error) {
	s, err := e.enter()
	if err != nil {
		return Report{}, err
	}
	defer s.end()
	r := Report{Commit: s.head}
	if e.DryRun {
		return r, nil
	}
	now, err := e.Store.Differing()
	if err != nil {
		return r, fmt.Errorf("comparing with your private repository: %w", err)
	}
	if !slices.Equal(now, told) {
		return r, errors.New("your private repository changed again meanwhile; run the command once more")
	}
	if r.Commit, err = e.Store.KeepMine(e.Machine); err != nil {
		return r, fmt.Errorf("continuing with this machine's files: %w", err)
	}
	r.Made = true
	return r, s.publish(&r)
}

// Wipe replaces everything saved, here and in the private repository, with one empty
// save. Projects should be forgotten first.
func (e *Engine) Wipe() error {
	s, err := e.enter()
	if err != nil {
		return err
	}
	defer s.end()
	if e.DryRun {
		return nil
	}
	if err := e.Store.Wipe(e.Machine); err != nil {
		return fmt.Errorf("emptying the private store: %w", err)
	}
	return nil
}

// OldLinks lists the symlinks in a project that an old aimd made: they lead into its
// store, wherever that is now, or into this one.
func (e *Engine) OldLinks(p Project) ([]string, error) {
	var found []string
	err := filepath.WalkDir(p.Root, func(full string, d fs.DirEntry, err error) error {
		if err != nil {
			return nil //nolint:nilerr // what cannot be read cannot be reported either
		}
		if d.IsDir() && d.Name() == ".git" {
			return fs.SkipDir
		}
		if d.Type()&fs.ModeSymlink == 0 {
			return nil
		}
		rel, err := filepath.Rel(p.Root, full)
		if err != nil {
			return fmt.Errorf("listing the project: %w", err)
		}
		to, err := os.Readlink(full)
		if err != nil {
			return nil //nolint:nilerr // gone again
		}
		if strings.HasSuffix(to, filepath.Join("/repos", p.Key, rel)) || under(to, e.Store.Dir()) {
			found = append(found, filepath.ToSlash(rel))
		}
		return nil
	})
	if err != nil {
		return nil, fmt.Errorf("looking for old links: %w", err)
	}
	return found, nil
}
