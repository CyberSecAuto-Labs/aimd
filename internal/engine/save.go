package engine

import (
	"errors"
	"fmt"
	"maps"
	"path/filepath"
	"slices"
	"strings"

	"github.com/CyberSecAuto-Labs/aimd/internal/capture"
	"github.com/CyberSecAuto-Labs/aimd/internal/hide"
	"github.com/CyberSecAuto-Labs/aimd/internal/history"
	"github.com/CyberSecAuto-Labs/aimd/internal/home"
	"github.com/CyberSecAuto-Labs/aimd/internal/projfs"
)

// Report is what a command did.
type Report struct {
	Project Project
	Result  capture.Result
	Commit  history.CommitID // the last save, new or not
	Made    bool             // this command made it
	Push    history.PushState
	// PushProblem explains a push that did not work.
	PushProblem string
	Visible     []string // tracked, but git shows it because of a rule in the project
	InGit       []string // already in the project's git, so it cannot be hidden
	// OnBranches lists tracked paths that switching to one of the named branches of
	// the project would replace. Only Track sets it.
	OnBranches map[string][]string
	// StillHidden means that Untrack was given something inside a tracked folder, which
	// git cannot show on its own.
	StillHidden bool
	// Shown means that git can see files that were hidden before.
	Shown    bool
	Warnings []string
	// Kept lists what earlier restores replaced and aimd could not save.
	Kept []projfs.Leftover
}

// Save saves the tracked files of a project. verb is recorded with the save.
func (e *Engine) Save(p Project, verb string) (Report, error) {
	s, err := e.begin(p)
	if err != nil {
		return Report{Project: p}, err
	}
	defer s.end()
	if !s.inStore {
		return Report{Project: s.p}, fmt.Errorf("%s: %w; use `aimd track` first", s.p.Root, ErrNotTracked)
	}
	return s.save(s.info, verb, true)
}

// save makes info the description of the project and saves its files. The commit is
// the save: what comes before can be thrown away, what comes after can be redone.
// partial goes on if some tracked paths cannot be hidden from git.
func (s *session) save(info history.Info, verb string, partial bool) (Report, error) {
	if s.e.DryRun {
		return s.preview(info)
	}
	kept, err := s.tidy()
	r := Report{Project: s.p, Commit: s.head, Kept: kept}
	if err != nil {
		return r, err
	}

	// Hide first. What is no longer tracked stays hidden until that is saved.
	both := info.Tracked
	for _, t := range s.info.Tracked {
		if !slices.Contains(both, t) {
			both = append(slices.Clone(both), t)
		}
	}
	if err := s.hide(&r, both, partial); err != nil {
		return r, err
	}
	if err := s.e.step("hidden"); err != nil {
		return r, err
	}

	r.Result, err = capture.Scan(capture.Input{
		Dir: s.dir, Info: info, Last: s.last, Answers: s.record.Answers[s.p.Key],
		Ask: s.e.Ask, Write: s.e.Store.WriteBlob, Step: s.e.Step,
		Unrestored: s.record.Projects[s.p.Key].Unrestored,
	})
	if err != nil {
		return r, fmt.Errorf("reading the tracked files: %w", err)
	}
	if err := s.recheck(&r, both, partial); err != nil {
		return r, err
	}
	if err := s.e.step("record"); err != nil {
		return r, err
	}
	// Answers must not be lost if the commit is the last thing that happens.
	unrestored := s.record.Projects[s.p.Key].Unrestored && s.anyMissing(r.Result.Files)
	if err := s.rememberPlace(unrestored, r.Result.Answers); err != nil {
		return r, err
	}
	if err := s.e.step("commit"); err != nil {
		return r, err
	}
	r.Made, err = s.commit(info, r.Result.Files, verb)
	r.Commit = s.head
	if err != nil {
		return r, err
	}
	return r, s.finish(&r, info, both)
}

// anyMissing reports whether one of the saved files is not here, whatever the reason.
func (s *session) anyMissing(files history.Tree) bool {
	for p := range files {
		if full := filepath.Join(s.p.Root, p); !exists(full) || !isFile(full) {
			return true
		}
	}
	return false
}

// preview is save without any effect. What was answered is not remembered.
func (s *session) preview(info history.Info) (r Report, err error) {
	r = Report{Project: s.p, Commit: s.head}
	if r.Result, err = s.look(info, s.e.Ask); err != nil {
		return r, err
	}
	if s.p.Git {
		if r.InGit, err = hide.InProjectGit(s.p.Root, info.Tracked); err != nil {
			return r, fmt.Errorf("looking into the project's git: %w", err)
		}
	}
	return r, nil
}

// commit records files as the last save of the project.
func (s *session) commit(info history.Info, files history.Tree, verb string) (made bool, err error) {
	before := s.info
	change := history.Change{Parent: s.head, Key: s.p.Key, Info: info, Files: files, Verb: verb, Machine: s.e.Machine}
	at, made, err := s.e.Store.Commit(change)
	if err == nil && !made && verb != backupVerb && s.replaced {
		// The same files as in a backup, but now they are the last save.
		change.Again = true
		at, made, err = s.e.Store.Commit(change)
	}
	if err != nil {
		return false, fmt.Errorf("saving: %w", err)
	}
	s.head, s.info, s.files = at, info, files
	if verb != backupVerb {
		s.last, s.replaced = files, false
	} else if made {
		s.replaced = true
	}
	if !slices.Equal(before.Tracked, info.Tracked) || !slices.Equal(before.Except, info.Except) {
		s.e.tellWatcher()
	}
	return made, s.e.step("committed")
}

// tellWatcher lets a running `aimd watch` know that it has something else to watch. If
// that fails, the watcher finds out a little later by itself.
func (e *Engine) tellWatcher() { _ = home.NoteChange(e.Home) }

// recheck makes sure that the project and what git sees of it are still what they
// were before the files were read, which can take a while.
func (s *session) recheck(r *Report, tracked []history.Tracked, partial bool) error {
	if err := errors.Join(s.dir.StillThere(), s.unchanged()); err != nil {
		return fmt.Errorf("the project changed meanwhile: %w", err)
	}
	err := hide.Verify(s.dir, tracked)
	var visible *hide.VisibleError
	if !errors.As(err, &visible) {
		r.Visible = nil
		if err != nil {
			return fmt.Errorf("checking what git sees: %w", err)
		}
		return nil
	}
	if r.Visible = visible.Paths; partial {
		return nil
	}
	return errors.Join(err, s.hide(&Report{}, s.info.Tracked, true))
}

// finish does what can be done again at any time after a save.
func (s *session) finish(r *Report, info history.Info, hidden []history.Tracked) error {
	if len(hidden) > len(info.Tracked) {
		r.Shown = s.p.Git
		if err := s.hide(r, info.Tracked, true); err != nil {
			return err
		}
	}
	warnings, err := hide.Searchable(s.dir, searchRules(info, r.Result))
	if err != nil {
		return fmt.Errorf("saved, but keeping the files searchable failed: %w", err)
	}
	r.Warnings = append(r.Warnings, warnings...)
	if s.p.Git {
		if r.InGit, err = hide.InProjectGit(s.p.Root, info.Tracked); err != nil {
			return fmt.Errorf("saved, but looking into the project's git failed: %w", err)
		}
	}
	return s.publish(r)
}

// publish refreshes the readable copies and pushes.
func (s *session) publish(r *Report) (err error) {
	if err := s.e.step("copies"); err != nil {
		return err
	}
	if err := s.e.Store.RefreshCopies(); err != nil {
		return fmt.Errorf("saved, but: %w", err)
	}
	if err := s.e.step("push"); err != nil {
		return err
	}
	if r.Push, err = s.e.Store.Push(r.Commit); err != nil {
		return fmt.Errorf("saved, but not pushed: %w", err)
	}
	r.PushProblem = s.e.Store.PushProblem()
	return s.e.step("done")
}

// hide hides paths from git and notes those that stay visible, if that is allowed.
func (s *session) hide(r *Report, tracked []history.Tracked, partial bool) error {
	err := hide.FromGit(s.dir, hide.Rules{Tracked: tracked, Partial: partial})
	var visible *hide.VisibleError
	if partial && errors.As(err, &visible) {
		r.Visible = visible.Paths
		return nil
	}
	if err != nil {
		return fmt.Errorf("hiding files from git: %w", err)
	}
	return nil
}

// searchRules lets search find what is saved, and nothing that was held back.
func searchRules(info history.Info, result capture.Result) hide.Rules {
	rules := hide.Rules{Tracked: info.Tracked, Closed: slices.Clone(info.Except)}
	for _, found := range []map[string]capture.Reason{result.Held, result.Skipped} {
		for p, why := range found {
			if why != capture.Deleted {
				rules.Closed = append(rules.Closed, p)
			}
			rules.Dotted = rules.Dotted || hasDot(p)
		}
	}
	for p := range result.Files {
		rules.Dotted = rules.Dotted || hasDot(p)
	}
	return rules
}

func hasDot(p string) bool { return strings.HasPrefix(p, ".") || strings.Contains(p, "/.") }

// remember writes down where the project is and the answers about its secrets.
func (s *session) remember(answers map[string]home.Answer) error {
	return s.rememberPlace(s.record.Projects[s.p.Key].Unrestored, answers)
}

func (s *session) rememberPlace(unrestored bool, answers map[string]home.Answer) error {
	dev, ino := s.dir.ID()
	place := home.Place{Path: s.p.Root, Dev: dev, Ino: ino, Git: s.p.Git, Unrestored: unrestored}
	if s.record.Projects[s.p.Key] == place && maps.Equal(s.record.Answers[s.p.Key], answers) {
		return nil
	}
	moved := s.record.Projects[s.p.Key] != place
	s.record.Projects[s.p.Key] = place
	delete(s.record.Answers, s.p.Key)
	if len(answers) > 0 {
		s.record.Answers[s.p.Key] = answers
	}
	if err := s.record.Save(s.e.Home); err != nil {
		return fmt.Errorf("remembering your answers: %w", err)
	}
	if moved {
		s.e.tellWatcher()
	}
	return nil
}
