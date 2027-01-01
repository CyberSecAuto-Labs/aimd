package engine

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/CyberSecAuto-Labs/aimd/internal/history"
	"github.com/CyberSecAuto-Labs/aimd/internal/lock"
)

// Publish pushes what earlier commands could not push, of any project.
func (e *Engine) Publish() (Report, error) {
	s, err := e.enter()
	if err != nil {
		return Report{}, err
	}
	defer s.end()
	r := Report{Commit: s.head}
	if e.DryRun || s.head == "" {
		return r, nil
	}
	return r, s.publish(&r)
}

// Elsewhere is what the private repository has and this machine does not know.
type Elsewhere struct {
	Keys []string // of the projects that differ

	here, there history.CommitID
}

// Elsewhere says what a push that found unknown saves was about.
func (e *Engine) Elsewhere() (x Elsewhere, err error) {
	// The commits first. If others come in now, KeepMine notices.
	if x.here, x.there, err = e.Store.Tips(); err == nil {
		x.Keys, err = e.Store.Differing()
	}
	if err != nil {
		return x, fmt.Errorf("comparing with your private repository: %w", err)
	}
	return x, nil
}

// KeepMine continues with this machine's files after a push found unknown saves, and
// pushes. told is what the user was asked about: if that has changed since, nothing
// happens.
func (e *Engine) KeepMine(told Elsewhere) (Report, error) {
	s, err := e.enter()
	if err != nil {
		return Report{}, err
	}
	defer s.end()
	r := Report{Commit: s.head}
	if e.DryRun {
		return r, nil
	}
	here, there, err := e.Store.Tips()
	if err != nil {
		return r, fmt.Errorf("comparing with your private repository: %w", err)
	}
	if here != told.here || there != told.there {
		return r, errors.New("the saves here or in your private repository changed again meanwhile; run the command once more")
	}
	if r.Commit, err = e.Store.KeepMine(e.Machine); err != nil {
		return r, fmt.Errorf("continuing with this machine's files: %w", err)
	}
	r.Made = true
	return r, s.publish(&r)
}

// ResetPlan is what a reset would do. Nothing else happens once the user agreed.
type ResetPlan struct {
	Projects []Known // those with a folder on this machine
	// Remote also empties the private repository.
	Remote bool

	here, there history.CommitID
}

// PlanReset prepares a reset. With remote, it asks the private repository for its
// present state, except in a dry run. No watcher may run, unless the caller says that it
// will stop the one there is before Reset.
func (e *Engine) PlanReset(remote, watched bool) (ResetPlan, error) {
	s, err := e.enter()
	if err != nil {
		return ResetPlan{}, err
	}
	defer s.end()
	if !e.DryRun && !watched {
		if running, err := lock.WatchRunning(e.Store.Dir()); err != nil {
			return ResetPlan{}, fmt.Errorf("looking for `aimd watch`: %w", err)
		} else if running {
			return ResetPlan{}, errWatching
		}
	}
	return s.planReset(remote)
}

var errWatching = errors.New("`aimd watch` is running; stop it first")

func (s *session) planReset(remote bool) (plan ResetPlan, err error) {
	plan.Remote = remote
	if !s.e.DryRun && remote {
		if err := s.e.Store.Refresh(); err != nil {
			return plan, fmt.Errorf("looking at your private repository: %w", err)
		}
	}
	if plan.here, plan.there, err = s.e.Store.Tips(); err != nil {
		return plan, fmt.Errorf("the private store: %w", err)
	}
	known, err := s.e.Projects()
	if err != nil {
		return plan, err
	}
	plan.Projects = slices.DeleteFunc(known, func(k Known) bool { return k.Root == "" })
	return plan, nil
}

func (p ResetPlan) same(other ResetPlan) bool {
	return p.here == other.here && (p.there == other.there || !p.Remote) &&
		slices.EqualFunc(p.Projects, other.Projects, func(a, b Known) bool { return a.Key == b.Key && a.Root == b.Root })
}

// ResetReport is what a reset did.
type ResetReport struct {
	Forgotten []Report
	Failed    map[string]error // by the project's name
	Emptied   bool             // the private repository
}

// Reset forgets every project of the plan, and then empties the private repository if
// the plan says so. If something has changed since the plan was made, nothing happens.
func (e *Engine) Reset(plan ResetPlan) (ResetReport, error) {
	r := ResetReport{Failed: map[string]error{}}
	s, err := e.enter()
	if err != nil {
		return r, err
	}
	defer s.end()
	if e.DryRun {
		return r, nil
	}
	// Nor may one start until this is done: it would save projects again.
	blocked, err := lock.BlockWatch(e.Store.Dir())
	if lock.IsBusy(err) {
		return r, errWatching
	}
	if err != nil {
		return r, fmt.Errorf("looking for `aimd watch`: %w", err)
	}
	defer func() { _ = blocked.Release() }()
	now, err := s.planReset(plan.Remote)
	if err != nil {
		return r, err
	}
	if !plan.same(now) {
		return r, errors.New("something was tracked or saved meanwhile, so nothing was changed; run it again")
	}
	for _, k := range plan.Projects {
		// Each project on its own, but all of them under one lock.
		one := &session{e: e, record: s.record, head: s.head, release: func() {}}
		done, err := one.forget(k.Project, false)
		s.head = one.head
		one.end()
		if err != nil {
			r.Failed[k.Name] = err
		}
		if err == nil || done.Shown {
			r.Forgotten = append(r.Forgotten, done)
		}
	}
	if len(r.Failed) > 0 || !plan.Remote {
		return r, nil
	}
	if err := e.Store.Wipe(e.Machine); err != nil {
		return r, fmt.Errorf("emptying your private repository: %w", err)
	}
	r.Emptied = true
	return r, nil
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
