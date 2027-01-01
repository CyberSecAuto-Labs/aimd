package engine

import (
	"errors"
	"fmt"
	"maps"

	"github.com/CyberSecAuto-Labs/aimd/internal/capture"
	"github.com/CyberSecAuto-Labs/aimd/internal/history"
	"github.com/CyberSecAuto-Labs/aimd/internal/home"
	"github.com/CyberSecAuto-Labs/aimd/internal/projfs"
)

// backupVerb marks saves of what a restore replaces. They do not count as "the last
// save", or restoring twice would bring back what the first time replaced.
const backupVerb = "backup"

// Tidy finishes what earlier restores left behind: it saves edits that came in at
// the last moment, and deletes what is a day old and saved. It returns what it could
// not save. Every command that writes does this first.
func (e *Engine) Tidy(p Project) ([]projfs.Leftover, error) {
	s, err := e.begin(p)
	if err != nil {
		return nil, err
	}
	defer s.end()
	return s.tidy()
}

func (s *session) tidy() (kept []projfs.Leftover, err error) {
	left, err := s.dir.Leftovers()
	if err != nil {
		return nil, fmt.Errorf("looking at replaced files: %w", err)
	}
	for _, l := range left {
		done, err := s.settle(l)
		if err != nil {
			return kept, err
		}
		if !done {
			kept = append(kept, l)
		}
	}
	return kept, nil
}

// settle deals with one leftover. It returns false if its content is not saved and
// cannot be.
func (s *session) settle(l projfs.Leftover) (bool, error) {
	if !l.Swapped {
		return s.discard(l, history.Proof{})
	}
	if l.Content == nil || l.Note.Path == "" {
		return false, nil
	}
	proof, err := s.saved(l.Note.Key, l.Note.Path, *l.Content)
	if err != nil {
		return false, err
	}
	if proof == nil {
		if l.Note.Key != s.p.Key || !s.inStore {
			return false, nil // another worktree's
		}
		at, err := s.saveLate(l.Note.Path, *l.Content)
		if err != nil || at == "" {
			return false, err
		}
		if proof, err = s.saved(l.Note.Key, l.Note.Path, *l.Content); err != nil || proof == nil {
			return false, err
		}
	}
	return s.discard(l, *proof)
}

// discard returns false if the leftover has to stay for good.
func (s *session) discard(l projfs.Leftover, proof history.Proof) (bool, error) {
	err := s.dir.Discard(l, proof, s.e.Store.Verify, s.e.now())
	switch {
	case errors.Is(err, projfs.ErrKept):
		return false, nil
	case err != nil && !errors.Is(err, projfs.ErrTooSoon):
		return false, fmt.Errorf("removing a replaced file: %w", err)
	}
	return true, nil
}

// saved returns the proof that some save holds this content of a file, or nil.
func (s *session) saved(key, path string, c projfs.Content) (*history.Proof, error) {
	versions, err := s.e.Store.Log(key, path, 0)
	if err != nil {
		return nil, fmt.Errorf("looking for a saved copy of %s: %w", path, err)
	}
	for _, v := range versions {
		if len(v.Changes) == 1 && v.Changes[0].Kind == history.Deleted {
			continue
		}
		proof, err := s.e.Store.Prove(key, path, v.ID)
		if err == nil && proof.Covers(key, path, c.Bytes, c.Exec) {
			return &proof, nil
		}
	}
	return nil, nil //nolint:nilnil // no proof is an answer, not a failure
}

// saveLate saves an edit that a restore displaced at the last moment, after the same
// checks as any other save. It returns "" if it may not.
func (s *session) saveLate(path string, c projfs.Content) (history.CommitID, error) {
	if !covered(s.info, path) || excepted(s.info, path) {
		return "", nil // the user untracked it since
	}
	for p := range s.files {
		if p != path && (under(p, path) || under(path, p)) {
			return "", nil // a folder has taken its place, or the place of one above it
		}
	}
	_, ok, err := s.maySave(path, c)
	if err != nil || !ok {
		return "", err
	}
	id, err := s.e.Store.WriteBlob(c.Bytes)
	if err != nil {
		return "", fmt.Errorf("saving the last edit of %s: %w", path, err)
	}
	files := maps.Clone(s.files)
	files[path] = history.File{Blob: id, Exec: c.Exec}
	if err := s.e.step("late"); err != nil {
		return "", err
	}
	if _, err := s.commit(s.info, files, backupVerb); err != nil {
		return "", err
	}
	return s.head, nil
}

// maySave asks about a likely secret and writes a new answer down.
func (s *session) maySave(path string, c projfs.Content) (capture.Reason, bool, error) {
	known := maps.Clone(s.record.Answers[s.p.Key])
	if known == nil {
		known = map[string]home.Answer{}
	}
	why, ok := capture.MaySave(path, c.Bytes, known, s.e.Ask)
	return why, ok, s.remember(known)
}
