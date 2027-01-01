// Package engine does the work of the commands: it decides in which order files are
// read, hidden, saved and put back. Stopped at any point, it can be run again.
package engine

import (
	"errors"
	"fmt"
	"maps"
	"strings"
	"time"

	"github.com/CyberSecAuto-Labs/aimd/internal/history"
	"github.com/CyberSecAuto-Labs/aimd/internal/home"
	"github.com/CyberSecAuto-Labs/aimd/internal/lock"
	"github.com/CyberSecAuto-Labs/aimd/internal/project"
	"github.com/CyberSecAuto-Labs/aimd/internal/projfs"
)

// Errors that callers act on.
var (
	ErrMoved        = errors.New("the project is not where aimd knows it")
	ErrSecondCopy   = errors.New("another copy of this project is already tracked")
	ErrRefusedPlace = errors.New("aimd cannot track files here")
	ErrNotTracked   = errors.New("not tracked")
)

// Engine works on the projects of one store.
type Engine struct {
	Home    string // aimd's own folder
	Store   *history.Store
	Machine string
	Ask     Asker // nil when there is nobody to ask
	Now     func() time.Time
	// LockWait is how long to wait for another aimd, lock.DefaultTimeout if zero.
	LockWait time.Duration
	// DryRun makes commands report what they would do. They write nothing, not
	// even the answers to questions, and take no lock.
	DryRun bool
	// Step runs between any two effects. Tests stop there; otherwise it is nil.
	Step func(name string) error

	// For tests.
	canSwap    func(d *projfs.Dir, rels []string) error
	beforeOpen func()
}

func (e *Engine) step(name string) error {
	if e.DryRun {
		return fmt.Errorf("stopped before %q: a dry run must not change anything", name)
	}
	if e.Step == nil {
		return nil
	}
	return e.Step(name)
}

func (e *Engine) now() time.Time {
	if e.Now == nil {
		return time.Now()
	}
	return e.Now()
}

// session is one command at work: it holds the store lock and the project folder.
type session struct {
	e       *Engine
	p       Project
	dir     *projfs.Dir
	record  *home.Record
	head    history.CommitID
	info    history.Info
	files   history.Tree
	inStore bool // the project has saves
	// last is what the last save says about each file. It differs from files if there
	// is a newer backup, which replaced says.
	last     history.Tree
	replaced bool
	// answers about secrets, if they differ from what is recorded.
	answers map[string]home.Answer
	moved   []string // tracked paths that nobody said whether to follow
	release func()
}

// begin takes the lock, then looks at the project again, which may have changed since
// ProjectFor returned it. The rest of the command works on that folder, even if
// another one takes its place.
func (e *Engine) begin(p Project) (*session, error) {
	s, err := e.enter()
	if err != nil {
		return nil, err
	}
	return s.start(p)
}

func (s *session) start(p Project) (*session, error) {
	s.p = p
	err := s.unchanged()
	if err == nil {
		err = s.open()
	}
	if err == nil {
		err = errors.Join(s.checkFolder(), s.checkCopies())
	}
	if err != nil {
		s.end()
		return nil, err
	}
	return s, nil
}

// enter takes the lock and looks at the store.
func (e *Engine) enter() (*session, error) {
	if e.DryRun {
		return e.load()
	}
	wait := e.LockWait
	if wait == 0 {
		wait = lock.DefaultTimeout
	}
	held, err := lock.AcquireWithTimeout(e.Store.Dir(), lock.Exclusive, wait)
	if err != nil {
		return nil, fmt.Errorf("waiting for the store: %w", err)
	}
	if err := e.Store.ClearLeftovers(); err != nil {
		_ = held.Release()
		return nil, fmt.Errorf("the private store: %w", err)
	}
	s, err := e.load()
	if err != nil {
		_ = held.Release()
		return nil, err
	}
	s.release = func() { _ = held.Release() }
	return s, nil
}

// load looks at the store without a lock, for commands that change nothing. What a
// save has committed never changes, so another aimd cannot get in the way.
func (e *Engine) load() (_ *session, err error) {
	s := &session{e: e, release: func() {}}
	if err := e.Store.Check(); err != nil {
		return nil, fmt.Errorf("the private store: %w", err)
	}
	if s.record, err = home.LoadRecord(e.Home); err != nil {
		return nil, fmt.Errorf("loading what aimd knows about this machine: %w", err)
	}
	if s.head, err = e.Store.Head(); err != nil {
		return nil, fmt.Errorf("the private store: %w", err)
	}
	return s, nil
}

// unchanged returns an error if the folder s.p is not the same project any more.
func (s *session) unchanged() error {
	now, _, err := find(s.p.Root, true, s.record)
	if err != nil {
		return err
	}
	if now.Key != s.p.Key || now.Root != s.p.Root || now.Git != s.p.Git {
		return movedTo(s.p.Root, "another project is there now")
	}
	s.p = now
	return nil
}

// open opens the folder of the project s.p and loads its last save.
func (s *session) open() (err error) {
	if err := errors.Join(s.e.checkPlace(s.p.Root), checkGitDir(s.p.gitDir)); err != nil {
		return err
	}
	if project.SameRemote(s.p.RemoteURL, s.e.Store.Address()) {
		return fmt.Errorf("%w: %s is pushed to the repository that aimd saves into, so whoever can read the project could read its private files; aimd needs a repository of its own",
			ErrRefusedPlace, s.p.Root)
	}
	s.info, s.files, err = s.e.Store.Load(s.head, s.p.Key)
	switch {
	case errors.Is(err, history.ErrNothingSaved):
		s.info = history.Info{Key: s.p.Key, Name: s.p.Name}
	case err != nil:
		return fmt.Errorf("the private store: %w", err)
	default:
		s.inStore = true
		if err := s.findLast(); err != nil {
			return err
		}
	}
	if err := s.keepRemote(); err != nil {
		return err
	}
	if s.dir, err = projfs.Open(s.p.Root, s.p.gitDir); err != nil {
		return fmt.Errorf("opening the project: %w", err)
	}
	s.dir.Step, s.dir.Now = s.e.Step, s.e.now
	return nil
}

// findLast looks for the last save behind the backups that restores made.
func (s *session) findLast() error {
	id, newest, err := s.e.Store.LastSave(s.p.Key, backupVerb)
	if err != nil {
		return fmt.Errorf("the private store: %w", err)
	}
	if s.last = s.files; newest || id == "" {
		return nil
	}
	_, last, err := s.e.Store.Load(id, s.p.Key)
	if err != nil {
		return fmt.Errorf("the private store: %w", err)
	}
	s.last, s.replaced = maps.Clone(s.files), true
	maps.Copy(s.last, last)
	return nil
}

// keepRemote makes sure that a project keeps the first remote it had. The key alone
// does not tell, if the project was tracked before it had one.
func (s *session) keepRemote() error {
	if s.p.RemoteURL == "" {
		return nil
	}
	if s.info.RemoteURL != "" && !project.SameRemote(s.info.RemoteURL, s.p.RemoteURL) {
		return movedTo(s.p.Root, "the repository there belongs to "+s.p.RemoteURL+" now")
	}
	s.info.RemoteURL = s.p.RemoteURL
	return nil
}

// checkCopies refuses a first track if the repository is known under the key it had
// before it got its remote.
func (s *session) checkCopies() error {
	if s.inStore || s.p.RemoteURL == "" {
		return nil
	}
	for key, place := range s.record.Projects {
		if key == s.p.Key || !place.Git || !strings.HasPrefix(key, "local~") {
			continue
		}
		info, _, err := s.e.Store.Load(s.head, key)
		if errors.Is(err, history.ErrNothingSaved) {
			continue
		}
		if err != nil {
			return fmt.Errorf("the private store: %w", err)
		}
		if first, err := project.DeriveKey(info.RemoteURL); err != nil || first != s.p.Key {
			continue
		}
		if exists(place.Path) {
			return secondCopy(place)
		}
		return movedTo(s.p.Root, "it was at "+place.Path)
	}
	return nil
}

// checkFolder makes sure that the open folder is the recorded one.
func (s *session) checkFolder() error {
	place, known := s.record.Projects[s.p.Key]
	if !known {
		if s.inStore {
			return fmt.Errorf("%w: it has saved files, but this machine has no record of its folder; run `aimd relocate` in it", ErrMoved)
		}
		return overlaps(s.record, &s.p, "")
	}
	if _, ino := s.dir.ID(); ino != place.Ino {
		return movedTo(s.p.Root, "there is a different folder at "+place.Path+" now")
	}
	return nil
}

func (s *session) end() {
	if s.dir != nil {
		_ = s.dir.Close()
	}
	s.release()
}
