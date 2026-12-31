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
	Write   func([]byte) (history.BlobID, error)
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

type scan struct {
	in      Input
	held    map[string]Reason
	skipped map[string]Reason
	folders map[string]bool // that held saved files
	// replies holds this scan's answers, also when it starts again.
	replies map[string]reply
}

type reply struct {
	block          string
	save, answered bool
}

// Scan compares the project with the last save. Every file is read once, and the
// bytes that were read are the ones that were checked and stored.
func Scan(in Input) (Result, error) {
	s := &scan{in: in, replies: map[string]reply{}, folders: map[string]bool{}}
	for p := range in.Last {
		for dir := path.Dir(p); dir != "."; dir = path.Dir(dir) {
			s.folders[dir] = true
		}
	}
	for try := 0; ; try++ {
		s.held, s.skipped = map[string]Reason{}, map[string]Reason{}
		before, err := s.list()
		if err != nil {
			return Result{}, err
		}
		respelled := s.collide(before)
		files, err := s.read(before)
		if err != nil {
			return Result{}, err
		}
		// Look again: a file moved from a folder not yet listed to one already
		// listed was in neither, and would look deleted.
		after, err := s.relist()
		if err != nil {
			return Result{}, err
		}
		settled := before.same(after)
		if settled || try == maxRestarts {
			return s.result(files, before, respelled, settled), nil
		}
	}
}

// found is one thing in a tracked path.
type found struct {
	path   string
	folder bool
	kind   projfs.Kind
}

type listing struct {
	entries []found
	files   []string // ordinary files to read, in order
	size    map[string]int64
	has     map[string]bool // files, as a set
}

func (l listing) same(other listing) bool { return slices.Equal(l.entries, other.entries) }

// relist lists again without changing what was held or skipped.
func (s *scan) relist() (listing, error) {
	held, skipped := s.held, s.skipped
	defer func() { s.held, s.skipped = held, skipped }()
	s.held, s.skipped = map[string]Reason{}, map[string]Reason{}
	return s.list()
}

func (s *scan) list() (listing, error) {
	l := listing{size: map[string]int64{}, has: map[string]bool{}}
	for _, t := range s.in.Info.Tracked {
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
	entries, unreadable, err := s.in.Dir.List(t.Path, func(e projfs.Entry) bool { return s.enter(e, t) })
	switch {
	case errors.Is(err, fs.ErrNotExist):
		return nil
	case errors.Is(err, projfs.ErrNotFolder):
		s.held[t.Path] = KindChanged
		return nil
	case err != nil:
		return fmt.Errorf("listing %s: %w", t.Path, err)
	}
	for _, p := range unreadable {
		s.held[p] = Unreadable
		l.entries = append(l.entries, found{path: p})
	}
	for _, e := range entries {
		if s.excepted(e.Path) || (e.Path != t.Path && ignorable(e.Path)) {
			continue
		}
		l.entries = append(l.entries, found{path: e.Path, folder: e.Kind == projfs.Folder, kind: e.Kind})
		if e.Kind == projfs.Folder {
			continue // enter dealt with it
		}
		if reason, held, ok := s.problem(e, t); ok {
			if held {
				s.held[e.Path] = reason
			} else {
				s.skipped[e.Path] = reason
			}
			continue
		}
		l.files = append(l.files, e.Path)
		l.has[e.Path] = true
		l.size[e.Path] = e.Size
	}
	return nil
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
	case (e.Path == t.Path && t.Dir) || s.folders[e.Path]:
		return KindChanged, true, true
	}
	return 0, false, false
}

// enter decides whether to look inside a folder, and notes why not.
func (s *scan) enter(e projfs.Entry, t history.Tracked) bool {
	if s.excepted(e.Path) || (e.Path != t.Path && ignorable(e.Path)) {
		return false
	}
	if history.CheckPath(e.Path) != nil {
		s.skipped[e.Path] = BadName
		return false
	}
	if _, wasFile := s.in.Last[e.Path]; wasFile || (e.Path == t.Path && !t.Dir) {
		s.held[e.Path] = KindChanged
		return false
	}
	checkout, err := s.in.Dir.IsCheckout(e.Path)
	if err != nil {
		return true // List will find out that it is unreadable
	}
	if checkout {
		s.skipped[e.Path] = NestedRepo
		return false
	}
	return true
}

// ignorable names are never worth a word: the inside of version control, and what
// Finder leaves behind.
func ignorable(p string) bool {
	switch strings.ToLower(path.Base(p)) {
	case ".git", ".hg", ".svn", ".jj", ".bzr", "_darcs", ".ds_store":
		return true
	}
	return false
}

func insideIgnorable(p string) bool {
	for ; p != "."; p = path.Dir(p) {
		if ignorable(p) {
			return true
		}
	}
	return false
}

// read stores the listed files, one at a time, and asks about likely secrets.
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
		if !s.allowed(p, c.Bytes) {
			continue
		}
		id, err := s.in.Write(c.Bytes)
		if err != nil {
			return nil, fmt.Errorf("storing %s: %w", p, err)
		}
		files[p] = history.File{Blob: id, Exec: c.Exec}
	}
	return files, nil
}

func (s *scan) isSkipped(p string) bool { _, ok := s.skipped[p]; return ok }

// allowed reports whether a file may be saved, and asks if it looks like a secret.
func (s *scan) allowed(p string, b []byte) bool {
	likely, block := Secret(p, b)
	if !likely {
		return true
	}
	save, answered := false, false
	if a, ok := s.in.Answers[p]; ok && (block == "" || a.KeyBlock == block) {
		save, answered = a.Save, true
	} else if r, ok := s.replies[p]; ok && r.block == block {
		save, answered = r.save, r.answered
	} else {
		if s.in.Ask != nil {
			save, answered = s.in.Ask.Secret(p)
		}
		s.replies[p] = reply{block: block, save: save, answered: answered}
	}
	switch {
	case !answered:
		s.held[p] = LikelySecret
	case !save:
		s.skipped[p] = Refused
	}
	return answered && save
}

func (s *scan) result(files history.Tree, l listing, respelled map[string]bool, settled bool) Result {
	fresh := maps.Clone(files)
	var gone []string
	for p, f := range s.in.Last {
		if _, ok := files[p]; ok || !s.covers(p) {
			continue
		}
		switch {
		case s.blocked(p) || insideIgnorable(p):
			files[p] = f
		case !settled:
			files[p] = f
			s.held[p] = Changing
		case !respelled[p]:
			gone = append(gone, p)
		}
	}
	slices.Sort(gone)
	for _, p := range s.deletions(gone, fresh, l) {
		files[p] = s.in.Last[p]
		s.held[p] = Deleted
	}

	r := Result{Files: files, Held: s.held, Skipped: s.skipped, Answers: s.answers(files, l, settled)}
	for p, f := range files {
		if old, ok := s.in.Last[p]; !ok {
			r.New = append(r.New, p)
		} else if old != f {
			r.Changed = append(r.Changed, p)
		}
	}
	for p := range s.in.Last {
		if _, ok := files[p]; !ok && s.covers(p) {
			r.Deleted = append(r.Deleted, p)
		}
	}
	slices.Sort(r.New)
	slices.Sort(r.Changed)
	slices.Sort(r.Deleted)
	return r
}

// answers returns the answers to remember: the old ones for files that still exist
// here or in the save, and the new ones.
func (s *scan) answers(files history.Tree, l listing, settled bool) map[string]home.Answer {
	known := map[string]home.Answer{}
	for p, a := range s.in.Answers {
		_, saved := files[p]
		if s.covers(p) && (l.has[p] || saved || s.blocked(p) || !settled) {
			known[p] = a
		}
	}
	for p, r := range s.replies {
		if r.answered {
			known[p] = home.Answer{Save: r.save, KeyBlock: r.block}
		}
	}
	return known
}

// blocked reports whether p or a folder above it was held or skipped.
func (s *scan) blocked(p string) bool {
	for ; p != "."; p = path.Dir(p) {
		if _, ok := s.held[p]; ok || s.isSkipped(p) {
			return true
		}
	}
	return false
}

// covers reports whether p belongs to a tracked path and was not untracked.
func (s *scan) covers(p string) bool {
	return !s.excepted(p) && slices.ContainsFunc(s.in.Info.Tracked, func(t history.Tracked) bool { return under(p, t.Path) })
}

func (s *scan) excepted(p string) bool {
	return slices.ContainsFunc(s.in.Info.Except, func(e string) bool { return under(p, e) })
}

// under reports whether p is dir or inside it.
func under(p, dir string) bool { return p == dir || strings.HasPrefix(p, dir+"/") }
