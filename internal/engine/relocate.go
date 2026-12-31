package engine

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/CyberSecAuto-Labs/aimd/internal/history"
	"github.com/CyberSecAuto-Labs/aimd/internal/project"
)

// Relocate records that the project key is now in the folder newRoot, because it was
// moved, or cloned again. The files stay as they are.
func (e *Engine) Relocate(key, newRoot string) (Project, error) {
	s, err := e.enter()
	if err != nil {
		return Project{}, err
	}
	defer s.end()
	p, err := at(newRoot)
	if err != nil {
		return p, err
	}
	if err := s.mayBecome(p, key); err != nil {
		return p, err
	}
	p.Key = key
	s.p = p
	if err := s.open(); err != nil {
		return p, err
	}
	// Hide before the first restore creates files there.
	var r Report
	if err := s.hide(&r, s.info.Tracked, true); err != nil {
		return p, err
	}
	if err := e.step("record"); err != nil {
		return p, err
	}
	return p, s.remember(s.record.Answers[key])
}

// at describes the folder root, whatever is recorded about it.
func at(root string) (Project, error) {
	dir, rest, err := resolve(root)
	if err != nil {
		return Project{}, err
	}
	if rest != "" {
		return Project{}, fmt.Errorf("%s is not a folder", root)
	}
	p := Project{Name: filepath.Base(dir), Root: dir}
	repo, err := project.At(dir)
	if errors.Is(err, project.ErrNotRepository) {
		return p, nil
	}
	if err != nil {
		return p, fmt.Errorf("looking for the project: %w", err)
	}
	if !sameFolder(repo.Root, dir) {
		return p, fmt.Errorf("%s is inside the repository %s; name that one", root, repo.Root)
	}
	p.Root, p.RemoteURL, p.Git, p.gitDir = repo.Root, repo.RemoteURL, true, repo.GitDir
	return p, nil
}

// mayBecome returns an error if the folder p cannot be the project key.
func (s *session) mayBecome(p Project, key string) error {
	info, _, err := s.e.Store.Load(s.head, key)
	if errors.Is(err, history.ErrNothingSaved) {
		return fmt.Errorf("%s: %w", key, ErrNotTracked)
	}
	if err != nil {
		return fmt.Errorf("the private store: %w", err)
	}
	for other, place := range s.record.Projects {
		if other == key {
			continue
		}
		if sameFolder(place.Path, p.Root) {
			return fmt.Errorf("%s is already the project %s", p.Root, other)
		}
		if _, err := inside(place.Path, p.Root, ""); err == nil && !place.Git && !p.Git {
			return fmt.Errorf("%s is inside the project %s", p.Root, other)
		}
	}
	place, known := s.record.Projects[key]
	if known {
		now, err := os.Stat(p.Root)
		if err != nil {
			return fmt.Errorf("finding the project: %w", err)
		}
		if inode(now) != place.Ino {
			if fi, err := os.Stat(place.Path); err == nil && inode(fi) == place.Ino {
				return fmt.Errorf("%w at %s; aimd supports one copy per machine", ErrSecondCopy, place.Path)
			}
		} else if p.RemoteURL == "" {
			return nil // the very same folder, which lost its remote or its repository
		}
	}
	return sameRemote(p, key, info)
}

// sameRemote returns an error if the folder p has another remote than the project.
func sameRemote(p Project, key string, info history.Info) error {
	want := key
	if strings.HasPrefix(key, "local~") {
		if info.RemoteURL == "" {
			return nil // nothing to compare
		}
		var err error
		if want, err = project.DeriveKey(info.RemoteURL); err != nil {
			return fmt.Errorf("the project's remote: %w", err)
		}
	}
	now := ""
	if p.RemoteURL != "" {
		var err error
		if now, err = project.DeriveKey(p.RemoteURL); err != nil {
			return fmt.Errorf("the remote of %s: %w", p.Root, err)
		}
	}
	if now != want {
		return fmt.Errorf("%s is not a copy of this project: its remote is %q", p.Root, p.RemoteURL)
	}
	return nil
}
