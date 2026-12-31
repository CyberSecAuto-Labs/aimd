// Package engine does the work of the commands: it decides in which order files are
// read, hidden, saved and put back. Stopped at any point, it can be run again.
package engine

import (
	"errors"
	"fmt"
	"time"

	"github.com/CyberSecAuto-Labs/aimd/internal/capture"
	"github.com/CyberSecAuto-Labs/aimd/internal/history"
	"github.com/CyberSecAuto-Labs/aimd/internal/home"
	"github.com/CyberSecAuto-Labs/aimd/internal/lock"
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
	Ask     capture.Asker // nil when there is nobody to ask
	Now     func() time.Time
	// LockWait is how long to wait for another aimd, lock.DefaultTimeout if zero.
	LockWait time.Duration
	// Step runs between any two effects. Tests stop there; otherwise it is nil.
	Step func(name string) error

	canSwap func(d *projfs.Dir, rels []string) error // for tests
}

func (e *Engine) step(name string) error {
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
	release func()
}

// begin takes the lock, then finds the project at path as it is now. The rest of
// the command works on that folder, even if another one takes its place.
func (e *Engine) begin(path string) (*session, error) {
	s, err := e.enter()
	if err != nil {
		return nil, err
	}
	if s.p, _, err = e.find(path, s.record); err == nil {
		err = s.open()
	}
	if err == nil {
		err = s.checkFolder()
	}
	if err != nil {
		s.end()
		return nil, err
	}
	return s, nil
}

// enter takes the lock and looks at the store.
func (e *Engine) enter() (_ *session, err error) {
	wait := e.LockWait
	if wait == 0 {
		wait = lock.DefaultTimeout
	}
	held, err := lock.AcquireWithTimeout(e.Store.Dir(), lock.Exclusive, wait)
	if err != nil {
		return nil, fmt.Errorf("waiting for the store: %w", err)
	}
	s := &session{e: e, release: func() { _ = held.Release() }}
	defer func() {
		if err != nil {
			s.end()
		}
	}()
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

// open opens the folder of the project s.p and loads its last save.
func (s *session) open() (err error) {
	if err := s.e.checkPlace(s.p.Root); err != nil {
		return err
	}
	s.info, s.files, err = s.e.Store.Load(s.head, s.p.Key)
	switch {
	case errors.Is(err, history.ErrNothingSaved):
		s.info = history.Info{Key: s.p.Key, Name: s.p.Name}
	case err != nil:
		return fmt.Errorf("the private store: %w", err)
	default:
		s.inStore = true
	}
	if s.p.RemoteURL != "" {
		s.info.RemoteURL = s.p.RemoteURL
	}
	if s.dir, err = projfs.Open(s.p.Root, s.p.gitDir); err != nil {
		return fmt.Errorf("opening the project: %w", err)
	}
	s.dir.Step, s.dir.Now = s.e.Step, s.e.now
	return nil
}

// checkFolder makes sure that the open folder is the recorded one.
func (s *session) checkFolder() error {
	place, known := s.record.Projects[s.p.Key]
	if !known {
		if s.inStore {
			return fmt.Errorf("%w: it has saved files, but this machine has no record of its folder; run `aimd relocate` in it", ErrMoved)
		}
		return nil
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
