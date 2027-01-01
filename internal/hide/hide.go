// Package hide keeps tracked files out of the project's Git and still searchable.
//
// Git does not look at files listed in .git/info/exclude. Search tools built on
// ripgrep skip those too, unless a root .ignore file lists them again. aimd keeps a
// block of its own lines in both files.
package hide

import (
	"bytes"
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/CyberSecAuto-Labs/aimd/internal/history"
	"github.com/CyberSecAuto-Labs/aimd/internal/projfs"
)

// madeUp stands for any file that may appear in a tracked folder.
const madeUp = ".aimd-check"

const searchFile = projfs.SearchFileName

// Rules is what must be hidden and searchable in a project.
type Rules struct {
	Tracked []history.Tracked
	// Closed is what search must not find inside tracked folders: files that were
	// not saved, and paths the user untracked.
	Closed []string
	// Dotted means that a tracked folder contains a name starting with a dot.
	Dotted bool
	// Partial hides what can be hidden, even if some of it stays visible. Without
	// it, one visible path takes everything back.
	Partial bool
	// Past returns other paths that aimd hid here before. Git may see them again once
	// they are not tracked any more. Every other line in aimd's block stays: another
	// aimd may have put it there. Without Past, no line counts as another's.
	Past func() ([]string, error)
}

// Warnings are things the user should know that did not stop the work.
type Warnings []string

const foreign = "the project has its own .ignore file, which aimd does not change, so search may miss tracked files"

var (
	// errForeign means that the root .ignore belongs to the project.
	errForeign = errors.New(foreign)
	// errShown means that git would show the root .ignore.
	errShown = errors.New("search may miss tracked files: aimd does not write an .ignore file here, because a .gitignore rule in the project (a line starting with \"!\") would make git show it")
)

// VisibleError means that the project's own rules cancel aimd's.
type VisibleError struct{ Paths []string }

func (e *VisibleError) Error() string {
	return fmt.Sprintf("git would still show %s; a .gitignore rule in the project (a line starting with \"!\") cancels the hiding",
		strings.Join(e.Paths, ", "))
}

// Apply does FromGit, then Searchable.
func Apply(d *projfs.Dir, r Rules) (Warnings, error) {
	hidden := FromGit(d, r)
	var visible *VisibleError
	if hidden != nil && (!errors.As(hidden, &visible) || !r.Partial) {
		return nil, hidden
	}
	warnings, err := Searchable(d, r)
	return warnings, errors.Join(hidden, err)
}

// FromGit hides the tracked paths through .git/info/exclude. It asks Git whether
// every path is really hidden, including files that do not exist yet, and returns a
// VisibleError if one is not. Nothing that was hidden and is still tracked becomes
// visible on the way.
func FromGit(d *projfs.Dir, r Rules) error {
	for _, t := range r.Tracked {
		if err := CheckName(t.Path); err != nil {
			return err
		}
	}
	if !d.InGit() {
		return nil
	}
	ours, _, err := ownsSearchFile(d)
	if err != nil {
		return err
	}
	return errors.Join(hideFromGit(d, r.asSpelled(d), ours), d.StillThere())
}

// Verify returns a VisibleError if git would show one of the tracked paths now.
func Verify(d *projfs.Dir, tracked []history.Tracked) error {
	if !d.InGit() {
		return nil
	}
	visible, err := Check(d.Path(), Probes(Rules{Tracked: tracked}.asSpelled(d).Tracked))
	if err != nil {
		return err
	}
	if len(visible) > 0 {
		return &VisibleError{Paths: reported(visible)}
	}
	return nil
}

// Others returns the paths that aimd's block hides although they are not tracked, such
// as those of an aimd with another folder.
func Others(d *projfs.Dir, tracked []history.Tracked) ([]string, error) {
	if !d.InGit() {
		return nil, nil
	}
	now, err := d.ReadShared(projfs.Exclude)
	if err != nil {
		return nil, fmt.Errorf("reading the exclude file: %w", err)
	}
	_, entries, _, _, err := splitBlock(string(now))
	if err != nil {
		return nil, fmt.Errorf("the exclude file: %w", err)
	}
	var others []string
	for _, e := range entries {
		p := patternPath(e)
		if e != "/"+searchFile && !slices.ContainsFunc(tracked, func(t history.Tracked) bool {
			return strings.HasPrefix(onThisSystem(p)+"/", onThisSystem(t.Path)+"/")
		}) {
			others = append(others, p)
		}
	}
	return others, nil
}

func onThisSystem(p string) string {
	if projfs.FoldsNames {
		return projfs.Fold(p)
	}
	return p
}

// Searchable lists the tracked paths in the root .ignore, so that search finds them
// although Git ignores them. That file names private files, so it is only written
// while Git ignores the file itself.
func Searchable(d *projfs.Dir, r Rules) (Warnings, error) {
	ours, inUse, err := ownsSearchFile(d)
	if err != nil {
		return nil, err
	}
	r = r.asSpelled(d)
	needed := needsSearchFile(r, d.InGit())
	var warnings Warnings
	if ours && (needed || inUse) {
		if err := setSearchEntry(d, true); err != nil {
			return nil, err
		}
		warnings, err = makeSearchable(d, r, needed)
		if errors.Is(err, errForeign) {
			err = nil
		}
		if err != nil {
			return nil, err
		}
		// The project may have got its own .ignore just now.
		if ours, _, err = ownsSearchFile(d); err != nil {
			return nil, err
		}
	}
	if !ours && needed {
		warnings = Warnings{foreign}
	}
	if !ours || len(r.Tracked) == 0 {
		// Git must see the project's own file.
		if err := setSearchEntry(d, false); err != nil {
			return nil, err
		}
	}
	return warnings, errors.Join(d.StillThere())
}

// SearchProblems says why search may miss tracked files. It changes nothing.
func SearchProblems(d *projfs.Dir, r Rules) (Warnings, error) {
	r = r.asSpelled(d)
	if !needsSearchFile(r, d.InGit()) {
		return nil, nil
	}
	ours, _, err := ownsSearchFile(d)
	if err != nil {
		return nil, err
	}
	if !ours {
		return Warnings{foreign}, nil
	}
	if d.InGit() {
		if visible, err := Check(d.Path(), []string{searchFile}); err != nil {
			return nil, err
		} else if len(visible) > 0 {
			return Warnings{errShown.Error()}, nil
		}
	}
	all, err := searchRules(d.Path(), r, d.InGit())
	if err != nil {
		return nil, err
	}
	r.Closed = nil
	want, err := searchRules(d.Path(), r, d.InGit())
	if err != nil {
		return nil, err
	}
	now, err := d.ReadShared(projfs.SearchFile)
	if err != nil {
		return nil, fmt.Errorf("reading %s: %w", searchFile, err)
	}
	if _, have, _, _, err := splitBlock(string(now)); err != nil {
		return nil, fmt.Errorf("%s: %w", searchFile, err)
	} else if len(have) < len(want) || !slices.Equal(have[:len(want)], want) || slices.ContainsFunc(have[len(want):], func(closed string) bool {
		// The next save adds what is missing here, but this leaves out too much.
		return !slices.Contains(all, closed)
	}) {
		return Warnings{"the rules in .ignore for searching tracked files are out of date; the next save renews them"}, nil
	}
	return nil, nil
}

// setSearchEntry hides the root .ignore from git, or stops hiding it.
func setSearchEntry(d *projfs.Dir, hidden bool) error {
	if !d.InGit() {
		return nil
	}
	const entry = "/" + searchFile
	_, err := edit(d, projfs.Exclude, func(old []string) []string {
		if hidden && slices.Contains(old, entry) {
			return old
		}
		rest := slices.DeleteFunc(slices.Clone(old), func(e string) bool { return e == entry })
		if hidden {
			rest = append(rest, entry)
		}
		return rest
	})
	return err
}

func makeSearchable(d *projfs.Dir, r Rules, needed bool) (Warnings, error) {
	var rules []string
	if needed {
		var err error
		if rules, err = searchRules(d.Path(), r, d.InGit()); err != nil {
			return nil, err
		}
	}
	err := writeSearchFile(d, rules)
	if errors.Is(err, errShown) {
		return Warnings{errShown.Error()}, writeSearchFile(d, nil)
	}
	if errors.Is(err, projfs.ErrOtherDisk) {
		return Warnings{"search may miss tracked files, because " + err.Error()}, nil
	}
	return nil, err
}

// asSpelled adds the present spelling of tracked paths that were renamed in a way
// that macOS takes for the same name. Git and search tools do not.
func (r Rules) asSpelled(d *projfs.Dir) Rules {
	if !projfs.FoldsNames {
		return r
	}
	tracked, closed := slices.Clone(r.Tracked), slices.Clone(r.Closed)
	for _, t := range r.Tracked {
		now, err := d.Spelling(t.Path)
		if err != nil || now == t.Path {
			continue // most likely it is not there, and will come back as it was
		}
		tracked = append(tracked, history.Tracked{Path: now, Dir: t.Dir})
		for _, c := range r.Closed {
			if rest, ok := strings.CutPrefix(c, t.Path); ok && (rest == "" || rest[0] == '/') {
				closed = append(closed, now+rest)
			}
		}
	}
	r.Tracked, r.Closed = tracked, closed
	return r
}

// Remove takes aimd's lines out of both files.
func Remove(d *projfs.Dir) error {
	ours, _, err := ownsSearchFile(d)
	if err != nil {
		return err
	}
	if ours {
		// First, because it names private files and must not become visible to git.
		if err := writeSearchFile(d, nil); err != nil && !errors.Is(err, errForeign) {
			return err
		}
	}
	if d.InGit() {
		if _, err := edit(d, projfs.Exclude, func([]string) []string { return nil }); err != nil {
			return err
		}
	}
	return nil
}

func hideFromGit(d *projfs.Dir, r Rules, searchFileIsOurs bool) error {
	entries, err := gitPatterns(d.Path(), paths(r.Tracked))
	if err != nil {
		return err
	}
	probes := Probes(r.Tracked)
	if searchFileIsOurs {
		// Also when nothing is tracked any more: Searchable has yet to empty it.
		entries = append(entries, "/"+searchFile)
		if !r.Partial && len(r.Tracked) > 0 {
			probes = append(probes, searchFile)
		} // otherwise Searchable warns and does without
	}

	// The old entries stay until the new ones are known to work.
	change, err := edit(d, projfs.Exclude, func(old []string) []string {
		return append(slices.Clone(entries), slices.DeleteFunc(slices.Clone(old), func(e string) bool { return slices.Contains(entries, e) })...)
	})
	if err != nil {
		return err
	}
	visible, err := Check(d.Path(), probes)
	if err != nil || (len(visible) > 0 && !r.Partial) {
		if undoErr := change.undo(d); undoErr != nil {
			return errors.Join(err, fmt.Errorf("undoing the change to the exclude file: %w", undoErr))
		}
	}
	if err != nil {
		return err
	}
	if len(visible) > 0 && !r.Partial {
		return &VisibleError{Paths: reported(visible)}
	}
	shown, err := gitPatterns(d.Path(), reported(visible))
	if err != nil {
		return err
	}
	others, err := r.others(d, change.old, entries)
	if err != nil {
		return err
	}
	_, err = edit(d, projfs.Exclude, func(old []string) []string {
		// A rule for a file can still work where the one for its folder does not.
		return append(slices.Clone(entries), slices.DeleteFunc(slices.Clone(old), func(e string) bool {
			return slices.Contains(entries, e) || !slices.Contains(others, e) &&
				!slices.ContainsFunc(shown, func(dir string) bool { return strings.HasPrefix(e, dir+"/") })
		})...)
	})
	if err == nil && len(visible) > 0 {
		return &VisibleError{Paths: reported(visible)}
	}
	return err
}

// others returns the lines in old that are not aimd's to remove.
func (r Rules) others(d *projfs.Dir, old, entries []string) ([]string, error) {
	if r.Past == nil {
		return nil, nil
	}
	without := func(lines, known []string) []string {
		return slices.DeleteFunc(slices.Clone(lines), func(e string) bool {
			return slices.ContainsFunc(known, func(k string) bool { return onThisSystem(e) == onThisSystem(k) })
		})
	}
	left := without(old, append(slices.Clone(entries), "/"+searchFile))
	if len(left) == 0 {
		return nil, nil
	}
	past, err := r.Past()
	if err != nil {
		return nil, err
	}
	known, err := gitPatterns(d.Path(), past)
	if err != nil {
		return nil, err
	}
	return without(left, known), nil
}

func gitPatterns(root string, paths []string) ([]string, error) {
	spelled, err := gitSpelling(root, paths)
	if err != nil {
		return nil, err
	}
	var patterns []string
	for _, p := range spelled {
		e, err := gitPattern(p)
		if err != nil {
			return nil, err
		}
		patterns = append(patterns, e)
	}
	return patterns, nil
}

// Probes returns the paths to check for the given tracked paths. A folder is checked
// under its name, as a folder, which matters while it does not exist, and with a
// made-up file inside.
func Probes(tracked []history.Tracked) []string {
	var probes []string
	for _, t := range tracked {
		probes = append(probes, t.Path)
		if t.Dir {
			probes = append(probes, t.Path+"/", t.Path+"/"+madeUp)
		}
	}
	return probes
}

// reported replaces made-up files by their folder.
func reported(visible []string) []string {
	var out []string
	for _, p := range visible {
		p = strings.TrimSuffix(strings.TrimSuffix(p, madeUp), "/")
		if !slices.Contains(out, p) {
			out = append(out, p)
		}
	}
	return out
}

// change is what an edit did to a shared file.
type change struct {
	file          projfs.Shared
	before, after []byte
	old           []string // aimd's entries before
}

// edit replaces the entries in aimd's block of a shared file.
func edit(d *projfs.Dir, file projfs.Shared, entries func(old []string) []string) (change, error) {
	c := change{file: file}
	err := d.EditShared(file, func(now []byte) ([]byte, error) {
		_, old, _, _, err := splitBlock(string(now))
		if err != nil {
			return nil, err
		}
		s, err := setBlock(string(now), entries(old))
		if err != nil {
			return nil, err
		}
		c.before, c.after, c.old = now, []byte(s), old
		if s == "" && now == nil {
			c.after = nil
		}
		return c.after, nil
	})
	if err != nil {
		return c, fmt.Errorf("changing aimd's lines: %w", err)
	}
	return c, nil
}

func (c change) undo(d *projfs.Dir) error {
	err := d.EditShared(c.file, func(now []byte) ([]byte, error) {
		if bytes.Equal(now, c.after) {
			return c.before, nil
		}
		if bytes.Equal(now, c.before) {
			return now, nil // done already
		}
		// Somebody else changed the file meanwhile: only our own lines go back.
		s, err := setBlock(string(now), c.old)
		return []byte(s), err
	})
	if err != nil {
		return fmt.Errorf("putting back aimd's lines: %w", err)
	}
	return nil
}

// ownsSearchFile reports whether aimd may write the root .ignore, and whether its
// lines are there now. One that the project already has is left alone, and so is one
// in the project's Git, even if it was only deleted here: aimd's lines name private
// files.
func ownsSearchFile(d *projfs.Dir) (ours, inUse bool, err error) {
	now, err := d.ReadShared(projfs.SearchFile)
	if errors.Is(err, projfs.ErrNotFile) {
		return false, false, nil
	}
	if err != nil {
		return false, false, fmt.Errorf("reading %s: %w", searchFile, err)
	}
	if now != nil {
		_, _, _, found, err := splitBlock(string(now))
		if err != nil {
			return false, false, fmt.Errorf("%s: %w", searchFile, err)
		}
		if !found {
			return false, false, nil
		}
		inUse = true
	}
	ours, err = notInGit(d)
	return ours, inUse, err
}

func notInGit(d *projfs.Dir) (bool, error) {
	if !d.InGit() {
		return true, nil
	}
	known, err := InProjectGit(d.Path(), []history.Tracked{{Path: searchFile}})
	return len(known) == 0, err
}

// writeSearchFile sets aimd's block in .ignore. It returns errForeign if the file
// belongs to the project by now, and errShown if git would show the new lines.
func writeSearchFile(d *projfs.Dir, rules []string) error {
	err := d.EditShared(projfs.SearchFile, func(now []byte) ([]byte, error) {
		_, old, _, found, err := splitBlock(string(now))
		if err != nil {
			return nil, err
		}
		if (now == nil || !found) && len(rules) == 0 {
			return now, nil
		}
		if d.InGit() && len(rules) > 0 {
			if visible, err := Check(d.Path(), []string{searchFile}); err != nil || len(visible) > 0 {
				return nil, errors.Join(err, errShown)
			}
		}
		if found && slices.Equal(old, rules) {
			return now, nil
		}
		if now != nil && !found {
			return nil, errForeign
		}
		if ok, err := notInGit(d); err != nil || !ok {
			return nil, errors.Join(err, errForeign)
		}
		s, err := setBlock(string(now), rules)
		if err != nil || s == "" {
			return nil, err
		}
		return []byte(s), nil
	})
	if err != nil {
		return fmt.Errorf("%s: %w", searchFile, err)
	}
	return nil
}

func paths(tracked []history.Tracked) []string {
	var out []string
	for _, t := range tracked {
		out = append(out, t.Path)
	}
	return out
}
