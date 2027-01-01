package engine

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/CyberSecAuto-Labs/aimd/internal/hide"
	"github.com/CyberSecAuto-Labs/aimd/internal/history"
	"github.com/CyberSecAuto-Labs/aimd/internal/home"
	"github.com/CyberSecAuto-Labs/aimd/internal/project"
)

// Relocate records that the project key is now in the folder newRoot, because it was
// moved, or cloned again. The files stay as they are. The report says which ones git
// shows there.
func (e *Engine) Relocate(key, newRoot string) (Report, error) {
	s, err := e.enter()
	if err != nil {
		return Report{}, err
	}
	defer s.end()
	p, err := at(newRoot)
	r := Report{Project: p}
	if err != nil {
		return r, err
	}
	if err := s.mayBecome(p, key); err != nil {
		return r, err
	}
	p.Key = key
	s.p, r.Project = p, p
	if err := s.open(); err != nil {
		return r, err
	}
	r.Commit = s.head
	if e.DryRun {
		return r, nil
	}
	// Hide before the first restore creates files there.
	if err := s.hide(&r, s.info.Tracked, true); err != nil {
		return r, err
	}
	if p.Git {
		if r.InGit, err = hide.InProjectGit(p.Root, s.info.Tracked); err != nil {
			return r, fmt.Errorf("looking into the project's git: %w", err)
		}
	}
	if err := s.dir.AdoptPlain(); err != nil {
		return r, fmt.Errorf("keeping replaced files out of git: %w", err)
	}
	if err := e.step("record"); err != nil {
		return r, err
	}
	// Answers about secrets are about the files of one folder, not about its copies.
	answers := s.record.Answers[key]
	place := s.record.Projects[key]
	if _, ino := s.dir.ID(); place.Ino != ino {
		answers, place.Unrestored = nil, true
	}
	return r, s.rememberPlace(place.Unrestored, answers)
}

// at describes the folder root, whatever is recorded about it.
func at(root string) (Project, error) {
	dir, rest, err := resolve(root, true)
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
		if sharesGit(place, &p) {
			return secondCopy(place)
		}
	}
	if err := overlaps(s.record, &p, key); err != nil {
		return err
	}
	place, known := s.record.Projects[key]
	if known {
		now, err := os.Stat(p.Root)
		if err != nil {
			return fmt.Errorf("finding the project: %w", err)
		}
		if inode(now) != place.Ino {
			if stillThere(place, p, key, info) {
				return secondCopy(place)
			}
		} else if p.RemoteURL == "" {
			return nil // the very same folder, which lost its remote or its repository
		}
	}
	return sameRemote(p, key, info)
}

// stillThere reports whether the project is where it was recorded, although p is
// another folder: the one that was recorded, or a copy that took its place.
func stillThere(place home.Place, p Project, key string, info history.Info) bool {
	fi, err := os.Stat(place.Path)
	if err != nil || sameFolder(place.Path, p.Root) {
		return false
	}
	if inode(fi) == place.Ino {
		return true
	}
	other, err := at(place.Path)
	return err == nil && other.RemoteURL != "" && sameRemote(other, key, info) == nil
}

// sameRemote returns an error if the folder p has another remote than the project.
func sameRemote(p Project, key string, info history.Info) error {
	if info.RemoteURL == "" && strings.HasPrefix(key, "local~") {
		return nil // nothing to compare
	}
	if !project.SameRemote(info.RemoteURL, p.RemoteURL) {
		return fmt.Errorf("%s is not a copy of this project: its remote is %q, not %q; if the address of the project changed, run `aimd remove %s`, then `aimd track <path>`",
			p.Root, p.RemoteURL, info.RemoteURL, info.Name)
	}
	return nil
}
