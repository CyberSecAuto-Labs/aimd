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
	"io/fs"
	"os"
	"path/filepath"
	"strings"

	"github.com/CyberSecAuto-Labs/aimd/internal/history"
	"github.com/CyberSecAuto-Labs/aimd/internal/projfs"
)

const (
	searchFile = ".ignore"
	// madeUp stands for any file that may appear in a tracked folder.
	madeUp = ".aimd-check"
)

// Rules is what must be hidden and searchable in a project.
type Rules struct {
	Git     bool // the project is a Git repository
	Tracked []history.Tracked
	// Closed is what search must not find inside tracked folders: files that were
	// not saved, and paths the user untracked.
	Closed []string
	// Dotted means that a tracked folder contains a name starting with a dot.
	Dotted bool
}

// Warnings are things the user should know that did not stop the work.
type Warnings []string

// VisibleError means that the project's own rules cancel aimd's.
type VisibleError struct{ Paths []string }

func (e *VisibleError) Error() string {
	return fmt.Sprintf("git would still show %s; a .gitignore rule in the project (a line starting with \"!\") cancels the hiding",
		strings.Join(e.Paths, ", "))
}

// Apply writes the rules to .git/info/exclude and .ignore. It asks Git whether
// every path is really hidden, including files that do not exist yet. If one is not,
// it puts the exclude file back and returns a VisibleError. excludePath is ""
// outside Git.
func Apply(root, excludePath string, r Rules) (Warnings, error) {
	ours, warnings, err := ownsSearchFile(root, r.Git)
	if err != nil {
		return nil, err
	}
	stage := stageFor(root, excludePath)
	if r.Git {
		if err := hideFromGit(root, excludePath, stage, r, ours); err != nil {
			return nil, err
		}
	}
	if !ours {
		if needsSearchFile(r) {
			return warnings, nil
		}
		return nil, nil
	}
	var rules []string
	if needsSearchFile(r) {
		if rules, err = searchRules(root, r); err != nil {
			return nil, err
		}
	}
	return nil, writeSearchFile(root, stage, rules)
}

// Remove takes aimd's lines out of both files.
func Remove(root, excludePath string) error {
	stage := stageFor(root, excludePath)
	if excludePath != "" {
		if _, _, err := edit(excludePath, stage, nil, false); err != nil {
			return err
		}
	}
	ours, _, err := ownsSearchFile(root, false)
	if err != nil || !ours {
		return err
	}
	return writeSearchFile(root, stage, nil)
}

// stageFor returns a private folder on the same disk as both files. Inside .git,
// nothing prepared there can show up in the project.
func stageFor(root, excludePath string) string {
	if excludePath == "" {
		return filepath.Join(root, projfs.PlainStaging)
	}
	return filepath.Join(filepath.Dir(filepath.Dir(excludePath)), "aimd")
}

func hideFromGit(root, excludePath, stage string, r Rules, searchFileIsOurs bool) error {
	spelled, err := gitSpelling(root, paths(r.Tracked))
	if err != nil {
		return err
	}
	var entries []string
	for _, p := range spelled {
		e, err := gitPattern(p)
		if err != nil {
			return err
		}
		entries = append(entries, e)
	}
	if searchFileIsOurs && len(entries) > 0 {
		entries = append(entries, "/"+searchFile)
	}
	before, after, err := edit(excludePath, stage, entries, false)
	if err != nil {
		return err
	}

	probes := Probes(r.Tracked)
	if searchFileIsOurs && len(entries) > 0 {
		probes = append(probes, searchFile)
	}
	visible, err := Check(root, probes)
	if err == nil && len(visible) == 0 {
		return nil
	}
	undo := func(now []byte) ([]byte, error) {
		if bytes.Equal(now, after) {
			return before, nil
		}
		// Somebody else changed the file meanwhile: only our own lines go back.
		_, old, _, _, err := splitBlock(string(before))
		if err != nil {
			return nil, err
		}
		s, err := setBlock(string(now), old)
		return []byte(s), err
	}
	if undoErr := projfs.EditShared(excludePath, stage, undo); undoErr != nil {
		return errors.Join(err, fmt.Errorf("undoing the change to %s: %w", excludePath, undoErr))
	}
	if err != nil {
		return err
	}
	return &VisibleError{Paths: reported(visible)}
}

// Probes returns the paths to check for the given tracked paths: each one, and a
// made-up file inside each folder.
func Probes(tracked []history.Tracked) []string {
	var probes []string
	for _, t := range tracked {
		probes = append(probes, t.Path)
		if t.Dir {
			probes = append(probes, t.Path+"/"+madeUp)
		}
	}
	return probes
}

// reported replaces made-up files by their folder.
func reported(visible []string) []string {
	var out []string
	seen := map[string]bool{}
	for _, p := range visible {
		p = strings.TrimSuffix(p, "/"+madeUp)
		if !seen[p] {
			seen[p] = true
			out = append(out, p)
		}
	}
	return out
}

// edit sets aimd's block in a file and returns the content before and after.
func edit(path, stage string, entries []string, deleteWhenEmpty bool) (before, after []byte, err error) {
	err = projfs.EditShared(path, stage, func(old []byte) ([]byte, error) {
		s, err := setBlock(string(old), entries)
		if err != nil {
			return nil, err
		}
		before, after = old, []byte(s)
		if s == "" && (deleteWhenEmpty || old == nil) {
			after = nil
		}
		return after, nil
	})
	if err != nil {
		return nil, nil, fmt.Errorf("%s: %w", path, err)
	}
	return before, after, nil
}

// ownsSearchFile reports whether aimd may write the root .ignore. One that the
// project already has is left alone, and so is one the project only deleted here.
func ownsSearchFile(root string, git bool) (bool, Warnings, error) {
	foreign := Warnings{"the project has its own .ignore file, which aimd does not change, so search may miss tracked files"}
	data, err := os.ReadFile(filepath.Join(root, searchFile))
	switch {
	case errors.Is(err, fs.ErrNotExist):
		if !git {
			return true, nil, nil
		}
		known, err := InProjectGit(root, []history.Tracked{{Path: searchFile}})
		if err != nil {
			return false, nil, err
		}
		if len(known) > 0 {
			return false, foreign, nil
		}
		return true, nil, nil
	case err != nil:
		return false, nil, fmt.Errorf("reading %s: %w", searchFile, err)
	}
	_, _, _, found, err := splitBlock(string(data))
	if err != nil {
		return false, nil, fmt.Errorf("%s: %w", filepath.Join(root, searchFile), err)
	}
	if !found {
		return false, foreign, nil
	}
	return true, nil, nil
}

func writeSearchFile(root, stage string, rules []string) error {
	_, _, err := edit(filepath.Join(root, searchFile), stage, rules, true)
	return err
}

func paths(tracked []history.Tracked) []string {
	var out []string
	for _, t := range tracked {
		out = append(out, t.Path)
	}
	return out
}
