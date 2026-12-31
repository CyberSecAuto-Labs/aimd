package cmd

import (
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/spf13/cobra"

	"github.com/CyberSecAuto-Labs/aimd/internal/engine"
	"github.com/CyberSecAuto-Labs/aimd/internal/home"
	"github.com/CyberSecAuto-Labs/aimd/internal/lock"
	"github.com/CyberSecAuto-Labs/aimd/internal/redact"
)

func (a *app) removeCmd() *cobra.Command {
	return a.yesFlag(&cobra.Command{
		Use:     "remove [<project>]",
		GroupID: "tracking",
		Short:   "Stop saving a whole project",
		Long: `Take a project out of your private store and forget it on this machine: this one, or
the one named. Its files stay where they are, and Git can see them afterwards. Saved
versions stay in the history of your private repository.`,
		Args: cobra.MaximumNArgs(1),
		RunE: func(_ *cobra.Command, args []string) error {
			e, err := a.openToWrite()
			if err != nil {
				return err
			}
			return a.remove(e, args)
		},
	})
}

func (a *app) remove(e *engine.Engine, args []string) error {
	known, err := e.Projects()
	if err != nil {
		return err //nolint:wrapcheck // says what to do
	}
	var k engine.Known
	if len(args) > 0 {
		if k, err = pick(known, args[0]); err != nil {
			return err
		}
	} else {
		// A folder that commands refuse can still be forgotten.
		p, _, err := e.ProjectFor(".")
		i := slices.IndexFunc(known, func(k engine.Known) bool { return p.Key != "" && k.Key == p.Key })
		if i < 0 {
			return errors.Join(errors.New("this is not a project that aimd knows; run `aimd remove <project>`"), err)
		}
		k = known[i]
	}
	if a.dryRun {
		a.ok("Would remove %s from your private store and forget it here", k.Name)
		return a.dry()
	}
	question := fmt.Sprintf("Stop saving %s and take it out of your private store? Its files stay here, and saved versions stay in history", k.Name)
	if yes, err := a.mustConfirm(question); err != nil || !yes {
		return err
	}
	r, err := e.Forget(k.Project, true)
	if err != nil {
		return err //nolint:wrapcheck // says what to do
	}
	a.ok("Removed %s", k.Name)
	if r.Project.Git {
		a.warn("Git can see its files now. Check `git status` before `git add .`")
	}
	a.pushed(r.Push, r.PushProblem)
	a.attention(r)
	return nil
}

func (a *app) resetCmd() *cobra.Command {
	var remote bool
	c := a.yesFlag(&cobra.Command{
		Use:     "reset",
		GroupID: "setup",
		Short:   "Undo aimd's changes in every project on this machine",
		Long: `Take aimd's lines out of .git/info/exclude and .ignore in every project on this
machine, and forget those projects. Run it before uninstalling aimd. All files stay
where they are, and Git can see them afterwards. Your private repository is not
changed.

With --remote, also empty your private repository, with its whole history. This cannot
be undone, so you have to type its address; --yes is not enough.`,
		Args: cobra.NoArgs,
		RunE: func(*cobra.Command, []string) error {
			e, err := a.openToWrite()
			if err != nil {
				return err
			}
			return a.reset(e, remote)
		},
	})
	c.Flags().BoolVar(&remote, "remote", false, "Also empty your private repository, with its history")
	return c
}

func (a *app) reset(e *engine.Engine, remote bool) error {
	known, err := e.Projects()
	if err != nil {
		return err //nolint:wrapcheck // says what to do
	}
	here := slices.DeleteFunc(slices.Clone(known), func(k engine.Known) bool { return k.Root == "" })
	if len(here) == 0 && !remote {
		a.plain("No project is recorded on this machine, so there is nothing to forget")
		return nil
	}
	for _, k := range here {
		a.info("%s at %s", k.Name, k.Root)
	}
	if a.dryRun {
		a.ok("Would forget %s on this machine", count(len(here), "project"))
		if remote {
			a.ok("Would empty your private repository, with its history")
		}
		return a.dry()
	}
	if running, err := lock.WatchRunning(a.store); err != nil {
		return fmt.Errorf("looking for `aimd watch`: %w", err)
	} else if running {
		return errors.New("`aimd watch` is running; stop it first")
	}
	if yes, err := a.confirmReset(len(here), remote); err != nil || !yes {
		return err
	}
	if err := a.forgetAll(e, here); err != nil {
		return err
	}
	if !remote {
		return nil
	}
	if err := e.Wipe(); err != nil {
		return err //nolint:wrapcheck // says what happened
	}
	a.ok("Emptied your private repository")
	return nil
}

func (a *app) confirmReset(projects int, remote bool) (bool, error) {
	if !remote {
		return a.mustConfirm(fmt.Sprintf("Forget %s on this machine? The files stay, and Git can see them afterwards", count(projects, "project")))
	}
	c, err := home.LoadConfig(a.home)
	if err != nil {
		return false, fmt.Errorf("finding your private repository: %w", err)
	}
	address := redact.URL(c.Remote)
	a.warn("This deletes everything in %s, for every machine and project, with all saved versions", address)
	a.prompt("Type that address to go on: ")
	line, _ := a.in.ReadString('\n')
	if strings.TrimSpace(line) != address {
		return false, errors.New("that is not the address; nothing was changed")
	}
	return true, nil
}

func (a *app) forgetAll(e *engine.Engine, here []engine.Known) error {
	done, git := 0, false
	for _, k := range here {
		r, err := e.Forget(k.Project, false)
		if err != nil {
			a.bad("%s: %v", k.Name, err)
			continue
		}
		done++
		git = git || r.Project.Git
		a.attention(r)
	}
	if done > 0 {
		a.ok("Forgot %s on this machine. All files stay where they are", count(done, "project"))
	}
	if git {
		a.warn("Git can see them now. Check `git status` before `git add .`")
	}
	if done < len(here) {
		return fmt.Errorf("%s could not be reset; fix that and run it again", count(len(here)-done, "project"))
	}
	return nil
}
