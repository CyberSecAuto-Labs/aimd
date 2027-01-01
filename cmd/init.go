package cmd

import (
	"errors"
	"fmt"
	"os"
	"slices"

	"github.com/spf13/cobra"

	"github.com/CyberSecAuto-Labs/aimd/internal/engine"
	"github.com/CyberSecAuto-Labs/aimd/internal/history"
	"github.com/CyberSecAuto-Labs/aimd/internal/home"
	"github.com/CyberSecAuto-Labs/aimd/internal/redact"
)

func (a *app) initCmd() *cobra.Command {
	return &cobra.Command{
		Use:     "init [<url>]",
		GroupID: "setup",
		Short:   "Set up aimd with your private repository",
		Long: `Connect aimd to a private Git repository of your own, where your files are saved.
Use a new, empty one, or one that aimd already uses on another machine.

The name of this machine is saved too, and is shown with each version. Choose another
one with --machine.`,
		Args: cobra.MaximumNArgs(1),
		RunE: func(_ *cobra.Command, args []string) error {
			address := ""
			if len(args) > 0 {
				address = args[0]
			} else {
				a.prompt("Address of your private Git repository: ")
				address, _ = a.typed()
			}
			if address == "" {
				return errors.New("no address given; run `aimd init <url>`")
			}
			return a.setUp(address)
		},
	}
}

func (a *app) setUp(address string) error {
	if a.nameless != nil {
		return a.nameless
	}
	// Commands run in any folder, so the address must mean the same everywhere.
	if _, err := os.Stat(address); err == nil {
		if address, err = home.Abs(address); err != nil {
			return fmt.Errorf("finding the repository: %w", err)
		}
	}
	old, err := home.LoadConfig(a.home)
	if err != nil && !errors.Is(err, home.ErrNoConfig) {
		return fmt.Errorf("reading the present setup: %w", err)
	}
	// What aimd knows about the files of this machine, such as the answers about
	// secrets, is in its folder, and is about one private repository.
	if old != nil && old.Remote != address {
		return a.otherRepository(redact.URL(old.Remote))
	}
	if a.dryRun {
		a.ok("Would set up aimd in %s with %s", a.home, redact.URL(address))
		return a.dry()
	}
	s, err := history.Init(a.store, address)
	if errors.Is(err, history.ErrOtherAddress) {
		return a.otherRepository("another repository")
	}
	if err != nil {
		return fmt.Errorf("setting up the private store: %w", err)
	}
	if err := home.Tighten(a.home, a.store); err != nil {
		return fmt.Errorf("protecting your files: %w", err)
	}
	// From now on, a missing one means that it was lost.
	if old == nil && !home.HasRecord(a.home) {
		if err := home.NewRecord().Save(a.home); err != nil {
			return fmt.Errorf("starting the list of projects: %w", err)
		}
	}
	now := home.Config{Remote: address, MachineName: a.machine}
	if old != nil && *old == now {
		a.ok("aimd is already set up with %s", redact.URL(address))
		return nil
	}
	if err := now.Save(a.home); err != nil {
		return fmt.Errorf("saving the setup: %w", err)
	}
	a.ok("aimd is set up")
	a.info("private repository: %s", redact.URL(address))
	a.info("this machine: %s", a.machine)
	return a.next(&engine.Engine{Home: a.home, Store: s})
}

func (a *app) otherRepository(now string) error {
	return fmt.Errorf("aimd already uses %s, with its store in %s; to start with another one, move %s away first, or set AIMD_HOME to another folder to have both", now, a.store, a.home)
}

// next says how to go on after init.
func (a *app) next(e *engine.Engine) error {
	known, err := e.Projects()
	if err != nil {
		return err //nolint:wrapcheck // says what to do
	}
	var away []string
	for _, k := range known {
		if k.Root == "" {
			away = append(away, k.Name)
		}
	}
	if len(away) == 0 {
		a.info("Next: go to a project and run `aimd track <path>`")
		return nil
	}
	a.info("Next: go to each project and run `aimd relocate <project>`, then `aimd restore`: %s", list(away))
	return nil
}

func (a *app) relocateCmd() *cobra.Command {
	return &cobra.Command{
		Use:     "relocate [<project>]",
		GroupID: "setup",
		Short:   "Tell aimd that a project is in this folder now",
		Long: `Run this in the new folder of a project after moving it, or on a new machine. Files
are not touched. Run 'aimd restore' afterwards to put back those that are missing.

The project can be left out if its Git remote says which one it is.`,
		Args: cobra.MaximumNArgs(1),
		RunE: func(_ *cobra.Command, args []string) error {
			e, err := a.openToWrite()
			if err != nil {
				return err
			}
			return a.relocate(e, args)
		},
	}
}

func (a *app) relocate(e *engine.Engine, args []string) error {
	known, err := e.Projects()
	if err != nil {
		return err //nolint:wrapcheck // says what to do
	}
	if len(known) == 0 {
		return errors.New("your private store has no projects yet; run `aimd track <path>` to start")
	}
	var k engine.Known
	if len(args) > 0 {
		if k, err = pick(known, args[0]); err != nil {
			return err
		}
	} else {
		// This folder may be refused for now, but its project is known.
		p, _, _ := e.ProjectFor(".")
		i := slices.IndexFunc(known, func(k engine.Known) bool { return p.Key != "" && k.Key == p.Key })
		if i < 0 {
			return fmt.Errorf("it is not clear which project this is; run `aimd relocate <project>` with one of: %s", list(names(known)))
		}
		k = known[i]
	}
	r, err := e.Relocate(k.Key, ".")
	if err != nil {
		return err //nolint:wrapcheck // says what to do
	}
	if a.dryRun {
		a.ok("%s would be at %s", k.Name, r.Project.Root)
		return a.dry()
	}
	a.ok("%s is at %s now", k.Name, r.Project.Root)
	a.visible(r.Visible, r.InGit)
	a.info("Run `aimd restore` to put back files that are missing")
	return nil
}

func names(known []engine.Known) []string {
	var all []string
	for _, k := range known {
		all = append(all, k.Name)
	}
	return all
}

// pick finds a project by its key or name.
func pick(known []engine.Known, given string) (engine.Known, error) {
	var found []engine.Known
	for _, k := range known {
		if k.Key == given {
			return k, nil
		}
		if k.Name == given {
			found = append(found, k)
		}
	}
	switch len(found) {
	case 0:
		return engine.Known{}, fmt.Errorf("there is no project %q; aimd knows: %s", given, list(names(known)))
	case 1:
		return found[0], nil
	}
	var keys []string
	for _, k := range found {
		keys = append(keys, k.Key)
	}
	return engine.Known{}, fmt.Errorf("%q is the name of several projects; use one of these instead: %s", given, list(keys))
}
