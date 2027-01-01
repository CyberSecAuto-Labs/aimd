package cmd

import (
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/spf13/cobra"

	"github.com/CyberSecAuto-Labs/aimd/internal/engine"
)

func (a *app) trackCmd() *cobra.Command {
	return a.yesFlag(&cobra.Command{
		Use:     "track <path>...",
		GroupID: "tracking",
		Short:   "Start saving files or folders of this project",
		Long: `Hide files or folders from the project's Git, and save them in your private store.
They stay where they are, as ordinary files. New files in a tracked folder are saved
too.

A file that the project's Git already has cannot be hidden. If another branch has a
file of the same name, switching to that branch replaces yours without a warning:
aimd says so, and can restore the last saved version.`,
		Args: cobra.MinimumNArgs(1),
		RunE: func(_ *cobra.Command, args []string) error {
			e, err := a.openToWrite()
			if err != nil {
				return err
			}
			return a.track(e, args)
		},
	})
}

func (a *app) track(e *engine.Engine, args []string) error {
	var before []engine.Known
	before, err := e.Projects()
	if err != nil {
		return err //nolint:wrapcheck // says what to do
	}
	r, err := e.Track(args)
	if err != nil {
		a.partly(r)
		return err //nolint:wrapcheck // says what to do
	}
	i := slices.IndexFunc(before, func(k engine.Known) bool { return k.Key == r.Project.Key })
	fresh := false
	for _, arg := range args {
		_, rel, err := e.Locate(arg)
		if err != nil {
			return err //nolint:wrapcheck // says what to do
		}
		folder := isFolder(filepath.Join(r.Project.Root, rel))
		if i >= 0 && covers(before[i], rel) {
			a.ok("%s is tracked already", withSlash(rel, folder))
			continue
		}
		fresh = true
		word := map[bool]string{true: "Would track", false: "Tracking"}[a.dryRun]
		if !folder {
			a.ok("%s %s", word, rel)
			continue
		}
		n := 0
		for p := range r.Result.Files {
			if strings.HasPrefix(p, rel+"/") {
				n++
			}
		}
		a.ok("%s %s/ (%s, new ones included)", word, rel, files(n))
	}
	if !fresh {
		a.saved(r)
	}
	a.visible(nil, r.InGit)
	r.InGit = nil
	a.otherBranches(r.OnBranches)
	a.pushed(r.Push, r.PushProblem)
	a.attention(r)
	if a.dryRun {
		return a.dry()
	}
	return nil
}

func isFolder(path string) bool {
	fi, err := os.Lstat(path)
	return err == nil && fi.IsDir()
}

func withSlash(rel string, folder bool) string {
	if folder {
		return rel + "/"
	}
	return rel
}

// covers reports whether a path was being saved already.
func covers(k engine.Known, rel string) bool {
	in := func(dir string) bool { return rel == dir || strings.HasPrefix(rel, dir+"/") }
	for _, x := range k.Except {
		if in(x) {
			return false
		}
	}
	for _, t := range k.Tracked {
		if in(t.Path) {
			return true
		}
	}
	return false
}

func (a *app) untrackCmd() *cobra.Command {
	return a.yesFlag(&cobra.Command{
		Use:     "untrack <path>",
		GroupID: "tracking",
		Short:   "Stop saving a file or folder",
		Long: `Stop saving a file or folder. It stays in the project, and its saved versions stay
in history. Git can see it afterwards, unless it is inside a folder that is still
tracked.`,
		Args: cobra.ExactArgs(1),
		RunE: func(_ *cobra.Command, args []string) error {
			e, err := a.openToWrite()
			if err != nil {
				return err
			}
			return a.untrack(e, args[0])
		},
	})
}

func (a *app) untrack(e *engine.Engine, given string) error {
	p, rel, err := e.Locate(given)
	if err != nil {
		return err //nolint:wrapcheck // says what to do
	}
	name, folder := rel, isFolder(filepath.Join(p.Root, rel))
	if rel == "" {
		name = p.Name
		if !a.dryRun {
			if yes, err := a.mustConfirm(fmt.Sprintf("Stop saving everything in %s? The files stay here, and saved versions stay in history", name)); err != nil || !yes {
				return err
			}
		}
	}
	r, err := e.Untrack(given)
	if err == nil || r.Made {
		a.untracked(r, name, folder)
	} else {
		a.partly(r)
	}
	return err //nolint:wrapcheck // says what to do
}

func (a *app) untracked(r engine.Report, rel string, folder bool) {
	if a.dryRun {
		a.ok("Would stop saving %s", rel)
		a.attention(r)
		_ = a.dry()
		return
	}
	stays, them, they := "The file stays here, and its", "it", "it is"
	if folder {
		stays, them, they = "The files stay here, and their", "them", "they are"
	}
	a.ok("Stopped saving %s. %s saved versions stay in history", rel, stays)
	switch {
	case r.StillHidden:
		a.info("%s still hidden from Git, because %s inside a tracked folder", strings.ToUpper(they[:1])+they[1:], they)
	case r.Project.Git:
		a.warn("Git can see %s now. Check `git status` before `git add .`", them)
	}
	a.pushed(r.Push, r.PushProblem)
	a.attention(r)
}
