package cmd

import (
	"errors"
	"fmt"
	"slices"

	"github.com/spf13/cobra"

	"github.com/CyberSecAuto-Labs/aimd/internal/engine"
	"github.com/CyberSecAuto-Labs/aimd/internal/history"
)

func (a *app) saveCmd() *cobra.Command {
	var all bool
	c := &cobra.Command{
		Use:     "save",
		GroupID: "saving",
		Short:   "Save the tracked files of this project and push them",
		Long: `Save what changed in the tracked files as a new version in your private store, and
push it to your private repository. Without a connection, the save is kept here and
pushed next time.

aimd asks before it saves a file that looks like a secret, and before it records
several files as deleted. With nobody to ask, it leaves those out, saves the rest and
says so.`,
		Args: cobra.NoArgs,
		RunE: func(*cobra.Command, []string) error {
			e, err := a.openToWrite()
			if err != nil {
				return err
			}
			if all {
				return a.saveAll(e)
			}
			return a.saveHere(e)
		},
	}
	c.Flags().BoolVar(&all, "all", false, "Save every project on this machine")
	return a.yesFlag(c)
}

func (a *app) saveHere(e *engine.Engine) error {
	p, _, err := e.ProjectFor(".")
	if err != nil {
		return err //nolint:wrapcheck // says what to do
	}
	r, err := e.Save(p, "save")
	if errors.Is(err, engine.ErrNotTracked) {
		a.notTracked(p)
		return nil
	}
	if err != nil {
		return err //nolint:wrapcheck // says what to do
	}
	return a.finish(e, r)
}

func (a *app) saveAll(e *engine.Engine) error {
	known, err := e.Projects()
	if err != nil {
		return err //nolint:wrapcheck // says what to do
	}
	known = slices.DeleteFunc(known, func(k engine.Known) bool { return k.Root == "" })
	if len(known) == 0 {
		a.plain("No project is tracked on this machine yet. Run `aimd track <path>` in one to start.")
		return nil
	}
	failed := 0
	for i, k := range known {
		if i > 0 {
			_, _ = fmt.Fprintln(a.Out)
		}
		a.plain("%s", k.Name)
		err := k.Problem
		if err == nil {
			var r engine.Report
			if r, err = e.Save(k.Project, "save"); err == nil {
				err = a.finish(e, r)
			}
		}
		if err != nil {
			a.bad("%v", err)
			failed++
		}
	}
	if failed > 0 {
		return fmt.Errorf("%s could not be saved", count(failed, "project"))
	}
	return nil
}

// finish prints a save, and asks how to go on after unknown saves.
func (a *app) finish(e *engine.Engine, r engine.Report) error {
	a.saved(r)
	if r.Push == history.UnknownSaves {
		if err := a.unknownSaves(e); err != nil {
			return err
		}
	} else {
		a.pushed(r.Push, r.PushProblem)
	}
	r.InGit = nil // said when it was tracked, and status shows it
	a.attention(r)
	if a.dryRun {
		return a.dry()
	}
	return nil
}

// unknownSaves asks whether to go on with this machine's files. Until then, nothing
// is pushed.
func (a *app) unknownSaves(e *engine.Engine) error {
	differ, err := e.Store.Differing()
	if err != nil {
		return fmt.Errorf("saved, but comparing with your private repository failed: %w", err)
	}
	where := ""
	if names := a.names(e, differ); len(names) > 0 {
		where = ", in: " + list(names)
	}
	a.warn("Not pushed: your private store has saves this machine doesn't know%s", where)
	yes, answered := a.confirm("Continue with this machine's files? The other versions stay in history")
	if !answered {
		a.info("Run `aimd save` in a terminal to decide. Until then, saves stay on this machine")
	}
	if !yes {
		return nil
	}
	r, err := e.KeepMine(differ)
	if err != nil {
		return err //nolint:wrapcheck // says what to do
	}
	a.pushed(r.Push, r.PushProblem)
	return nil
}

// names returns the names of projects, or their keys if this machine does not know
// them.
func (a *app) names(e *engine.Engine, keys []string) []string {
	known, err := e.Projects()
	if err != nil {
		return keys // good enough for a question
	}
	names := slices.Clone(keys)
	for _, k := range known {
		if i := slices.Index(keys, k.Key); i >= 0 {
			names[i] = k.Name
		}
	}
	return names
}
