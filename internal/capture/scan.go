// Package capture finds out what changed in a project since the last save, and what
// of it may be saved. It never writes to the project.
package capture

import (
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"path"
	"slices"
	"strings"

	"github.com/CyberSecAuto-Labs/aimd/internal/history"
	"github.com/CyberSecAuto-Labs/aimd/internal/home"
	"github.com/CyberSecAuto-Labs/aimd/internal/projfs"
)

// Reason is why something was not saved.
type Reason int

// The reasons.
const (
	LikelySecret Reason = iota
	Refused
	TooBig
	Changing
	Unreadable
	Link
	Special
	NestedRepo
	BadName
	KindChanged
	Deleted
	Moved
)

func (r Reason) String() string {
	return [...]string{
		"looks like a secret",
		"you chose not to save it",
		"bigger than 50 MB",
		"keeps changing",
		"cannot be read",
		"a symlink",
		"not an ordinary file",
		"a Git checkout of its own",
		"its name cannot be saved",
		"changed between file and folder",
		"deleted here, not confirmed",
		"moved inside the project, not confirmed",
	}[r]
}

// Asker gets the answers that only the user can give. answered is false when there
// is nobody to ask.
type Asker interface {
	Secret(path string) (save, answered bool)
	Deletions(paths []string) (record, answered bool)
}

// Input is what Scan works from.
type Input struct {
	Dir     *projfs.Dir
	Info    history.Info
	Last    history.Tree // the last save
	Answers map[string]home.Answer
	Ask     Asker // may be nil
	// Unrestored means that even a single missing file is only recorded after an answer.
	Unrestored bool
	// Moved lists tracked paths whose files seem to be elsewhere. That they are gone is
	// not recorded.
	Moved []string
	Write func([]byte) (history.BlobID, error)
	// Step runs after each tracked path was listed. Tests stop or interfere there.
	Step func(name string) error
}

// Result is what to save.
type Result struct {
	// Files is the complete new state. Items that could not be saved are in it with
	// their last saved version.
	Files                 history.Tree
	New, Changed, Deleted []string
	Held                  map[string]Reason // needs an answer or another try
	Skipped               map[string]Reason // will not be saved as it is
	// Answers replaces Input.Answers, and must be on disk before Files is saved.
	Answers map[string]home.Answer
}

// maxRestarts limits how often a scan starts again because files were added, moved
// or deleted while it ran.
const maxRestarts = 3

// Scan compares the project with the last save. Every file is read once, and the
// bytes that were read are the ones that were checked and stored.
func Scan(in Input) (Result, error) {
	s := newScan(in)
	for try := 0; ; try++ {
		before, err := s.list()
		if err != nil {
			return Result{}, err
		}
		s.held, s.skipped, s.waiting = maps.Clone(before.held), maps.Clone(before.skipped), nil
		respelled := s.collide(before)
		files, err := s.read(before)
		if err != nil {
			return Result{}, err
		}
		// Look again: a file moved from a folder not yet listed to one already
		// listed was in neither, and would look deleted.
		after, err := s.list()
		if err != nil {
			return Result{}, err
		}
		gone, back := s.missing(before, respelled)
		settled := before.same(after) && !back
		if !settled && try < maxRestarts {
			continue
		}
		// Only now, so that nobody is asked about files of an abandoned try.
		if err := s.askSecrets(files); err != nil {
			return Result{}, err
		}
		return s.result(files, before, respelled, gone, settled), nil
	}
}

type scan struct {
	in      Input
	held    map[string]Reason
	skipped map[string]Reason
	waiting []secret // likely secrets without an answer yet

	// Saved files, and the folders that held them, by their folded name.
	savedFiles, savedFolders map[string][]string
}

// secret is a file that is only stored once the user said so.
type secret struct {
	path, block string
	content     projfs.Content
}

func newScan(in Input) *scan {
	s := &scan{in: in, savedFiles: map[string][]string{}, savedFolders: map[string][]string{}}
	seen := map[string]bool{}
	for p := range in.Last {
		s.savedFiles[projfs.Fold(p)] = append(s.savedFiles[projfs.Fold(p)], p)
		for dir := path.Dir(p); dir != "." && !seen[dir]; dir = path.Dir(dir) {
			seen[dir] = true
			s.savedFolders[projfs.Fold(dir)] = append(s.savedFolders[projfs.Fold(dir)], dir)
		}
	}
	return s
}

// was reports whether p, or on macOS the same name in another spelling, is in saved.
func (s *scan) was(saved map[string][]string, p string) bool {
	return slices.ContainsFunc(saved[projfs.Fold(p)], func(old string) bool {
		if old == p {
			return true
		}
		now, err := s.in.Dir.Spelling(old)
		return err == nil && now == p
	})
}

// found is one thing in a tracked path.
type found struct {
	path   string
	folder bool
	kind   projfs.Kind
}

// listing is what the tracked paths contained at one time.
type listing struct {
	entries       []found
	files         []string // ordinary files to read, in order
	size          map[string]int64
	has           map[string]bool // files, as a set
	held, skipped map[string]Reason
}

func (l listing) same(other listing) bool {
	return slices.Equal(l.entries, other.entries) && maps.Equal(l.held, other.held) && maps.Equal(l.skipped, other.skipped)
}

func (s *scan) list() (listing, error) {
	l := listing{size: map[string]int64{}, has: map[string]bool{}, held: map[string]Reason{}, skipped: map[string]Reason{}}
	for _, t := range s.in.Info.Tracked {
		if slices.ContainsFunc(s.in.Info.Tracked, func(o history.Tracked) bool { return o.Path != t.Path && under(t.Path, o.Path) }) {
			continue // a part of another one
		}
		if err := s.listOne(&l, t); err != nil {
			return l, err
		}
		if s.in.Step != nil {
			if err := s.in.Step("listed " + t.Path); err != nil {
				return l, err
			}
		}
	}
	return l, nil
}

func (s *scan) listOne(l *listing, t history.Tracked) error {
	if outer := s.checkoutAbove(t.Path); outer != "" {
		l.skipped[outer] = NestedRepo
		return nil
	}
	entries, unreadable, err := s.in.Dir.List(t.Path, func(e projfs.Entry) bool { return s.enter(l, e, t) })
	switch {
	case errors.Is(err, fs.ErrNotExist):
		return nil
	case errors.Is(err, projfs.ErrNotFolder):
		l.held[t.Path] = KindChanged
		return nil
	case err != nil:
		return fmt.Errorf("listing %s: %w", t.Path, err)
	}
	for _, p := range unreadable {
		l.held[p] = Unreadable
	}
	for _, e := range entries {
		if s.excepted(e.Path) || (e.Path != t.Path && Ignorable(e.Path)) {
			continue
		}
		l.entries = append(l.entries, found{path: e.Path, folder: e.Kind == projfs.Folder, kind: e.Kind})
		if e.Kind == projfs.Folder {
			continue // enter dealt with it
		}
		if reason, held, ok := s.problem(e, t); ok {
			if held {
				l.held[e.Path] = reason
			} else {
				l.skipped[e.Path] = reason
			}
			continue
		}
		l.files = append(l.files, e.Path)
		l.has[e.Path] = true
		l.size[e.Path] = e.Size
	}
	return nil
}

// checkoutAbove returns the folder above a tracked path that has become a Git
// checkout of its own, or "". What is inside belongs to that project now.
func (s *scan) checkoutAbove(p string) string {
	outer := ""
	for dir := path.Dir(p); dir != "."; dir = path.Dir(dir) {
		if is, err := s.in.Dir.IsCheckout(dir); err == nil && is {
			outer = dir
		}
	}
	return outer
}

// problem returns why something that is not a folder cannot be saved.
func (s *scan) problem(e projfs.Entry, t history.Tracked) (r Reason, held, ok bool) {
	switch {
	case history.CheckPath(e.Path) != nil:
		return BadName, false, true
	case e.Kind == projfs.Link:
		return Link, false, true
	case e.Kind != projfs.File:
		return Special, false, true
	case (e.Path == t.Path && t.Dir) || s.was(s.savedFolders, e.Path):
		return KindChanged, true, true
	}
	return 0, false, false
}

// enter decides whether to look inside a folder, and notes why not.
func (s *scan) enter(l *listing, e projfs.Entry, t history.Tracked) bool {
	if s.excepted(e.Path) || (e.Path != t.Path && Ignorable(e.Path)) {
		return false
	}
	if history.CheckPath(e.Path) != nil {
		l.skipped[e.Path] = BadName
		return false
	}
	if (e.Path == t.Path && !t.Dir) || s.was(s.savedFiles, e.Path) {
		l.held[e.Path] = KindChanged
		return false
	}
	checkout, err := s.in.Dir.IsCheckout(e.Path)
	if err != nil {
		return true // List will find out that it is unreadable
	}
	if checkout {
		l.skipped[e.Path] = NestedRepo
		return false
	}
	return true
}

// Ignorable names are never worth a word: the inside of version control, and what
// Finder leaves behind.
func Ignorable(p string) bool {
	switch strings.ToLower(path.Base(p)) {
	case ".git", ".hg", ".svn", ".jj", ".bzr", "_darcs", ".ds_store":
		return true
	}
	return false
}

func insideIgnorable(p string) bool {
	for ; p != "."; p = path.Dir(p) {
		if Ignorable(p) {
			return true
		}
	}
	return false
}

// read stores the listed files, one at a time. Likely secrets without an answer are
// not stored but kept in waiting.
func (s *scan) read(l listing) (history.Tree, error) {
	files := history.Tree{}
	for _, p := range l.files {
		if s.isSkipped(p) {
			continue // its name collides with another
		}
		if l.size[p] > projfs.SizeLimit {
			s.skipped[p] = TooBig
			continue
		}
		c, err := s.in.Dir.Read(p, projfs.SizeLimit)
		switch {
		case errors.Is(err, projfs.ErrTooBig):
			s.skipped[p] = TooBig
			continue
		case errors.Is(err, projfs.ErrChanging), errors.Is(err, projfs.ErrNotFile), errors.Is(err, projfs.ErrNotFolder), errors.Is(err, fs.ErrNotExist):
			s.held[p] = Changing
			continue
		case err != nil:
			s.held[p] = Unreadable
			continue
		}
		if likely, block := Secret(p, c.Bytes); likely {
			a, known := s.in.Answers[p]
			if !known || (block != "" && a.KeyBlock != block) {
				s.waiting = append(s.waiting, secret{path: p, block: block, content: c})
				continue
			}
			if !a.Save {
				s.skipped[p] = Refused
				continue
			}
		}
		if err := s.store(files, p, c); err != nil {
			return nil, err
		}
	}
	return files, nil
}

func (s *scan) store(files history.Tree, p string, c projfs.Content) error {
	id, err := s.in.Write(c.Bytes)
	if err != nil {
		return fmt.Errorf("storing %s: %w", p, err)
	}
	files[p] = history.File{Blob: id, Exec: c.Exec}
	return nil
}

// askSecrets asks about the waiting files and stores those that may be saved. What
// stays in waiting has an answer.
func (s *scan) askSecrets(files history.Tree) error {
	var answered []secret
	for _, w := range s.waiting {
		save, ok := false, false
		if s.in.Ask != nil {
			save, ok = s.in.Ask.Secret(w.path)
		}
		switch {
		case !ok:
			s.held[w.path] = LikelySecret
			continue
		case !save:
			s.skipped[w.path] = Refused
		default:
			if err := s.store(files, w.path, w.content); err != nil {
				return err
			}
		}
		answered = append(answered, w)
	}
	s.waiting = answered
	return nil
}

func (s *scan) result(files history.Tree, l listing, respelled map[string]string, gone []string, settled bool) Result {
	r := Result{Files: files, Held: s.held, Skipped: s.skipped, Answers: s.answers(files, l, settled)}
	fresh := map[history.File]int{}
	for p, f := range files {
		if _, known := s.in.Last[p]; !known {
			fresh[f]++
		}
	}
	for old, now := range respelled {
		if f, ok := files[now]; ok {
			fresh[f]-- // explains only the file that had this name before
		} else {
			files[old] = s.in.Last[old] // not saved under its new name
		}
	}
	keep, reason := gone, Changing
	if settled {
		for _, p := range gone {
			if s.moved(p) {
				files[p], s.held[p] = s.in.Last[p], Moved
			}
		}
		left := slices.DeleteFunc(slices.Clone(gone), s.moved)
		keep, reason = s.deletions(left, fresh, l), Deleted
	}
	for _, p := range keep {
		files[p] = s.in.Last[p]
		s.held[p] = reason
	}
	for p, f := range s.in.Last {
		_, renamed := respelled[p]
		if _, ok := files[p]; !ok && !renamed && !slices.Contains(gone, p) && s.tracked(p) {
			files[p] = f // blocked, or untracked inside a tracked folder
		}
	}

	for p, f := range files {
		if old, ok := s.in.Last[p]; !ok {
			r.New = append(r.New, p)
		} else if old != f {
			r.Changed = append(r.Changed, p)
		}
	}
	for p := range s.in.Last {
		if _, ok := files[p]; !ok && s.tracked(p) {
			r.Deleted = append(r.Deleted, p)
		}
	}
	slices.Sort(r.New)
	slices.Sort(r.Changed)
	slices.Sort(r.Deleted)
	return r
}

// answers returns the answers to remember: the new ones, and the old ones for files
// that are still there or cannot be looked at.
func (s *scan) answers(files history.Tree, l listing, settled bool) map[string]home.Answer {
	known := map[string]home.Answer{}
	for p, a := range s.in.Answers {
		if s.covers(p) && (l.has[p] || s.blocked(path.Dir(p)) || s.held[p] == Unreadable && s.isHeld(p) || s.moved(p) || !settled) {
			known[p] = a
		}
	}
	for _, w := range s.waiting {
		_, save := files[w.path]
		known[w.path] = home.Answer{Save: save, KeyBlock: w.block}
	}
	return known
}

func (s *scan) moved(p string) bool {
	return slices.ContainsFunc(s.in.Moved, func(t string) bool { return under(p, t) })
}

func (s *scan) isSkipped(p string) bool { _, ok := s.skipped[p]; return ok }

func (s *scan) isHeld(p string) bool { _, ok := s.held[p]; return ok }

// blocked reports whether p or a folder above it was held or skipped.
func (s *scan) blocked(p string) bool {
	for ; p != "."; p = path.Dir(p) {
		if s.isHeld(p) || s.isSkipped(p) {
			return true
		}
	}
	return false
}

// tracked reports whether p belongs to a tracked path.
func (s *scan) tracked(p string) bool {
	return slices.ContainsFunc(s.in.Info.Tracked, func(t history.Tracked) bool { return under(p, t.Path) })
}

// covers reports whether p belongs to a tracked path and was not untracked.
func (s *scan) covers(p string) bool { return s.tracked(p) && !s.excepted(p) }

func (s *scan) excepted(p string) bool {
	return slices.ContainsFunc(s.in.Info.Except, func(e string) bool {
		// In doubt, what the user untracked stays out.
		return under(p, e) || (projfs.FoldsNames && under(projfs.Fold(p), projfs.Fold(e)))
	})
}

// under reports whether p is dir or inside it.
func under(p, dir string) bool { return p == dir || strings.HasPrefix(p, dir+"/") }
