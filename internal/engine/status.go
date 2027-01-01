package engine

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/CyberSecAuto-Labs/aimd/internal/capture"
	"github.com/CyberSecAuto-Labs/aimd/internal/hide"
	"github.com/CyberSecAuto-Labs/aimd/internal/history"
	"github.com/CyberSecAuto-Labs/aimd/internal/home"
	"github.com/CyberSecAuto-Labs/aimd/internal/projfs"
)

// Status is how a project differs from its last save, and what needs attention.
type Status struct {
	Tracked               []history.Tracked
	Changed, New, Deleted []string
	Held, Skipped         map[string]capture.Reason
	InGit, Visible        []string            // see Report
	Exposed               []string            // see Report
	Moves                 []Move              // see Report
	OtherBranches         map[string][]string // see Report.OnBranches
	// Leftovers are files that a restore replaced and that are not saved anywhere.
	Leftovers []projfs.Leftover
	// Unpushed counts saves of any project, and UnknownSaves means the remote has some
	// that this machine lacks. Both are as of the last contact with the remote.
	Unpushed     int
	UnknownSaves bool
	Warnings     []string
}

// Clean reports whether everything is saved and pushed, and nothing needs attention.
func (s Status) Clean() bool {
	return len(s.Changed)+len(s.New)+len(s.Deleted)+len(s.Held)+len(s.Skipped)+len(s.InGit)+len(s.Visible)+len(s.Exposed)+
		len(s.OtherBranches)+len(s.Leftovers)+s.Unpushed+len(s.Warnings) == 0 && !s.UnknownSaves
}

// statusTries limits how often Status starts again because of saves that came in.
const statusTries = 3

// Status compares a project with its last save. It writes nothing, asks nothing and
// does not wait for other commands.
func (e *Engine) Status(p Project) (st Status, err error) {
	for range statusTries {
		var at, now history.CommitID
		if st, at, err = e.status(p); err != nil {
			return st, err
		}
		// Half from before a save and half from after it, a status could call an edit
		// saved that is not.
		if now, err = e.Store.Head(); err != nil {
			return st, fmt.Errorf("the private store: %w", err)
		}
		if now == at {
			return st, nil
		}
	}
	st.Warnings = append(st.Warnings, "another aimd is saving right now, so this may be out of date; try again")
	return st, nil
}

// status also returns the save it compared with.
func (e *Engine) status(p Project) (st Status, at history.CommitID, err error) {
	s, err := e.load()
	if err != nil {
		return st, "", err
	}
	at = s.head
	if s, err = s.start(p); err != nil {
		return st, at, err
	}
	defer s.end()
	if !s.inStore {
		return st, at, fmt.Errorf("%s: %w", s.p.Root, ErrNotTracked)
	}
	moves, err := s.moves()
	if err != nil {
		return st, at, err
	}
	for _, m := range moves {
		s.moved = append(s.moved, m.From.Path)
	}
	r, err := s.look(s.info, nil)
	if err != nil {
		return st, at, err
	}
	st = Status{Tracked: s.info.Tracked, Changed: r.Changed, New: r.New, Deleted: r.Deleted, Held: r.Held, Skipped: r.Skipped, Moves: moves}
	st.Exposed = s.exposed(r)
	if err := s.lookAtGit(&st); err != nil {
		return st, at, err
	}
	if st.Leftovers, err = s.unsaved(); err != nil {
		return st, at, err
	}
	if st.Unpushed, st.UnknownSaves, err = e.Store.Pending(); err != nil {
		return st, at, fmt.Errorf("comparing with your private repository: %w", err)
	}
	search, err := hide.SearchProblems(s.dir, searchRules(s.info, r))
	if err != nil {
		return st, at, fmt.Errorf("checking the rules for search: %w", err)
	}
	st.Warnings = append(st.Warnings, search...)
	changed, err := s.dir.ChangedCopies()
	if err != nil {
		return st, at, fmt.Errorf("looking at replaced files: %w", err)
	}
	for _, where := range changed {
		st.Warnings = append(st.Warnings, "another program changed an old copy of .git/info/exclude or .ignore, which aimd keeps at "+where)
	}
	return st, at, nil
}

// unreadBranches returns the warning about branches that could not be looked at.
func unreadBranches(names []string) []string {
	if len(names) == 0 {
		return nil
	}
	return []string{"this is a partial clone without the files of " + strings.Join(names, ", ") +
		", so aimd cannot tell whether switching there would replace tracked files"}
}

func (s *session) lookAtGit(st *Status) (err error) {
	if !s.p.Git {
		return nil
	}
	if st.InGit, err = hide.InProjectGit(s.p.Root, s.info.Tracked); err != nil {
		return fmt.Errorf("looking into the project's git: %w", err)
	}
	var unread []string
	if st.OtherBranches, unread, err = hide.OnOtherBranches(s.p.Root, s.info.Tracked); err != nil {
		return fmt.Errorf("looking at the project's other branches: %w", err)
	}
	st.Warnings = append(st.Warnings, unreadBranches(unread)...)
	others, err := s.hiddenByOthers(s.info.Tracked)
	if err != nil {
		return err
	}
	st.Warnings = append(st.Warnings, others...)
	st.Visible, err = s.visible(s.info.Tracked)
	return err
}

// unsaved returns the displaced files whose content is in no save.
func (s *session) unsaved() ([]projfs.Leftover, error) {
	all, err := s.dir.Leftovers()
	if err != nil {
		return nil, fmt.Errorf("looking at replaced files: %w", err)
	}
	var found []projfs.Leftover
	for _, l := range all {
		if !l.Swapped {
			continue // only prepared, never used
		}
		if l.Content != nil && l.Note.Path != "" {
			proof, err := s.saved(l.Note.Key, l.Note.Path, *l.Content)
			if err != nil {
				return nil, err
			}
			if proof != nil {
				continue
			}
		}
		found = append(found, l)
	}
	return found, nil
}

// Known is a project in the private store, or one that is only recorded here.
type Known struct {
	Project // Root is "" if this machine has no folder for it
	Tracked []history.Tracked
	Except  []string // untracked inside tracked folders
	// Problem is why commands refuse to work on it, for example ErrMoved.
	Problem error
}

// Projects lists all projects, sorted by key.
func (e *Engine) Projects() ([]Known, error) {
	s, err := e.load()
	if err != nil {
		return nil, err
	}
	keys, err := e.Store.Keys(s.head)
	if err != nil {
		return nil, fmt.Errorf("the private store: %w", err)
	}
	for key := range s.record.Projects {
		if !slices.Contains(keys, key) {
			keys = append(keys, key)
		}
	}
	slices.Sort(keys)
	var known []Known
	for _, key := range keys {
		k, err := s.known(key)
		if err != nil {
			return nil, err
		}
		known = append(known, k)
	}
	return known, nil
}

func (s *session) known(key string) (Known, error) {
	k := Known{Project: Project{Key: key, Name: key}}
	info, _, err := s.e.Store.Load(s.head, key)
	switch {
	case errors.Is(err, history.ErrNothingSaved):
		k.Problem = ErrNotTracked
	case err != nil: // the others may be fine
		k.Problem = fmt.Errorf("the private store: %w", err)
	default:
		k.Name, k.RemoteURL, k.Tracked, k.Except = info.Name, info.RemoteURL, info.Tracked, info.Except
	}
	place, here := s.record.Projects[key]
	if !here {
		k.Problem = errors.Join(k.Problem, fmt.Errorf("%w: this machine has no record of its folder", ErrMoved))
		return k, nil
	}
	k.Root, k.Git = place.Path, place.Git
	now, _, err := find(place.Path, true, s.record)
	switch {
	case !exists(place.Path):
		k.Problem = errors.Join(k.Problem, movedTo(place.Path, "that folder is gone"))
	case !isStill(place):
		k.Problem = errors.Join(k.Problem, movedTo(place.Path, "there is a different folder now"))
	case err != nil:
		k.Problem = errors.Join(k.Problem, err)
	case now.Key != key || now.Root != place.Path:
		k.Problem = errors.Join(k.Problem, movedTo(place.Path, "another project is there now"))
	case k.Problem == nil:
		k.Project = now
		k.Name = info.Name
	}
	return k, nil
}

// Forget takes aimd's entries out of a project and drops it from this machine's
// records, and with fromStore from the store as well. Its files stay, also in the
// history, but git can see them afterwards. Only the project's key counts. If the
// project is gone already, this pushes a removal that could not be pushed before.
func (e *Engine) Forget(p Project, fromStore bool) (Report, error) {
	s, err := e.enter()
	if err != nil {
		return Report{Project: p}, err
	}
	defer s.end()
	return s.forget(p, fromStore)
}

func (s *session) forget(p Project, fromStore bool) (Report, error) {
	e := s.e
	place, here := s.record.Projects[p.Key]
	info, _, err := e.Store.Load(s.head, p.Key)
	inStore := err == nil
	if err != nil && !errors.Is(err, history.ErrNothingSaved) {
		return Report{Project: p}, fmt.Errorf("the private store: %w", err)
	}
	if !here && !inStore {
		return s.finishForget(p, fromStore)
	}
	s.p = Project{Key: p.Key, Name: info.Name, Root: place.Path, Git: place.Git}
	r := Report{Project: s.p, Commit: s.head}
	if e.DryRun {
		return r, nil
	}
	if here {
		why, err := s.openForgotten(place)
		if err != nil {
			return r, err
		}
		if here = why == ""; !here {
			r.Warnings = append(r.Warnings, fmt.Sprintf("aimd's lines in .git/info/exclude and .ignore stay as they are, because %s", why))
		} else if r.Kept, err = s.tidy(); err != nil {
			return r, err
		}
		r.Commit = s.head
	}
	if fromStore && inStore {
		if err := e.step("commit"); err != nil {
			return r, err
		}
		change := history.Change{Parent: s.head, Key: p.Key, Info: info, Remove: true, Verb: "remove", Machine: e.Machine}
		if r.Commit, r.Made, err = e.Store.Commit(change); err != nil {
			return r, fmt.Errorf("removing the project from the store: %w", err)
		}
	}
	// Only now. Until the removal is saved, git must not see the files.
	if here {
		if err := s.unhide(&r); err != nil {
			return r, err
		}
	}
	if fromStore {
		if err := s.publish(&r); err != nil {
			return r, err
		}
	}
	// Last: until then, a second try can still finish the rest.
	if err := e.step("record"); err != nil {
		return r, err
	}
	delete(s.record.Projects, p.Key)
	delete(s.record.Answers, p.Key)
	if err := s.record.Save(e.Home); err != nil {
		return r, fmt.Errorf("forgetting the project: %w", err)
	}
	e.tellWatcher()
	return r, nil
}

// finishForget pushes an earlier removal, if there is one to push.
func (s *session) finishForget(p Project, fromStore bool) (Report, error) {
	r := Report{Project: p, Commit: s.head}
	none := fmt.Errorf("%s: %w", p.Key, ErrNotTracked)
	if !fromStore || s.head == "" || s.e.DryRun {
		return r, none
	}
	if err := s.publish(&r); err != nil || r.Push != history.Pushed {
		return r, errors.Join(none, err)
	}
	return r, nil
}

// isStill reports whether the recorded folder is where it was.
func isStill(place home.Place) bool {
	fi, err := os.Stat(place.Path)
	return err == nil && inode(fi) == place.Ino
}

// openForgotten opens the folder of a project that is being removed. If that is not
// the folder aimd wrote its lines into, or git cannot say so, it returns why.
func (s *session) openForgotten(place home.Place) (why string, err error) {
	if !isStill(place) {
		return fmt.Sprintf("the project is not at %s any more", place.Path), nil
	}
	now, err := at(place.Path)
	if err != nil {
		return fmt.Sprintf("git cannot read %s: %v", place.Path, err), nil //nolint:nilerr // a reason, not a failure
	}
	if now.Git != place.Git {
		return fmt.Sprintf("%s has become another kind of project", place.Path), nil
	}
	// Without the remote, which may have changed: that is one reason to forget.
	s.p.gitDir = now.gitDir
	for key, other := range s.record.Projects {
		if key != s.p.Key && sharesGit(other, &s.p) {
			return fmt.Sprintf("%s shares its repository with %s", place.Path, other.Path), nil
		}
	}
	if s.e.beforeOpen != nil {
		s.e.beforeOpen()
	}
	if err := s.open(); err != nil {
		return "", err
	}
	// The folder that is open now counts, whatever was there a moment ago.
	if _, ino := s.dir.ID(); ino != place.Ino || s.dir.StillThere() != nil {
		return fmt.Sprintf("the project is not at %s any more", place.Path), nil //nolint:nilerr // a reason, not a failure
	}
	return "", nil
}

// unhide takes aimd's entries out of the open project.
func (s *session) unhide(r *Report) error {
	if err := s.e.step("unhide"); err != nil {
		return err
	}
	r.Shown = s.p.Git
	if err := hide.Remove(s.dir); err != nil {
		return fmt.Errorf("taking aimd's lines out: %w", err)
	}
	left, err := s.dir.Leftovers()
	if err != nil {
		return fmt.Errorf("looking at replaced files: %w", err)
	}
	if len(left) > 0 {
		r.Warnings = append(r.Warnings, "files that a restore replaced lately are still in "+filepath.Dir(filepath.Dir(left[0].Where)))
	}
	return nil
}
