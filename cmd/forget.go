package cmd

import (
	"errors"
	"fmt"
	"maps"
	"slices"

	"github.com/spf13/cobra"

	"github.com/CyberSecAuto-Labs/aimd/internal/engine"
	"github.com/CyberSecAuto-Labs/aimd/internal/home"
	"github.com/CyberSecAuto-Labs/aimd/internal/redact"
	"github.com/CyberSecAuto-Labs/aimd/internal/service"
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
		// A folder that commands refuse can still be forgotten, but not through a copy.
		p, _, err := e.ProjectFor(".")
		i := slices.IndexFunc(known, func(k engine.Known) bool { return p.Key != "" && k.Key == p.Key })
		if i < 0 {
			return errors.Join(errors.New("this is not a project that aimd knows; run `aimd remove <project>`"), err)
		}
		k = known[i]
		if errors.Is(err, engine.ErrSecondCopy) {
			return fmt.Errorf("%w; to stop saving that one, run `aimd remove %s`", err, k.Name)
		}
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
	switch {
	case err == nil:
		a.ok("Removed %s", k.Name)
	case r.Made:
		a.ok("Took %s out of the private store on this machine", k.Name)
	}
	if r.Shown {
		a.warn("Git can see its files now. Check `git status` before `git add .`")
	}
	a.pushed(r.Push, r.PushProblem)
	a.attention(r)
	return err //nolint:wrapcheck // says what to do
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
changed. If 'aimd service' runs, it is stopped first.

With --remote, also replace the main branch of your private repository with an empty
one. This cannot be undone, so you have to type its address; --yes is not enough. Other
branches there, and the stores of your other machines, keep what they have.`,
		Args: cobra.NoArgs,
		RunE: func(*cobra.Command, []string) error {
			e, err := a.openToWrite()
			if err != nil {
				return err
			}
			return a.reset(e, remote)
		},
	})
	c.Flags().BoolVar(&remote, "remote", false, "Also empty the main branch of your private repository")
	return c
}

func (a *app) reset(e *engine.Engine, remote bool) error {
	s, st, err := a.backgroundService()
	if err != nil {
		return fmt.Errorf("the background service cannot be stopped: %w", err)
	}
	on := st.Installed || st.Running
	if on {
		if err := mustBeOurs(s); err != nil {
			return err
		}
	}
	plan, err := e.PlanReset(remote, on)
	if err != nil {
		return err //nolint:wrapcheck // says what to do
	}
	nothing := len(plan.Projects) == 0 && !remote
	if nothing && !on {
		a.nothingToForget()
		return nil
	}
	for _, k := range plan.Projects {
		a.info("%s at %s", k.Name, k.Root)
	}
	if a.dryRun {
		return a.wouldReset(plan, on)
	}
	if yes, err := a.confirmReset(plan, on); err != nil || !yes {
		return err
	}
	if on {
		if plan, err = a.stopFor(e, s, plan); err != nil {
			return err
		}
	}
	if nothing && len(plan.Projects) == 0 {
		a.nothingToForget()
		return nil
	}
	r, err := e.Reset(plan)
	a.forgotten(r, len(plan.Projects))
	if err != nil {
		return err //nolint:wrapcheck // says what happened
	}
	if n := len(r.Failed); n > 0 {
		return fmt.Errorf("%s could not be reset; fix that and run it again", count(n, "project"))
	}
	if r.Emptied {
		a.ok("Emptied your private repository")
	}
	return nil
}

func (a *app) wouldReset(plan engine.ResetPlan, on bool) error {
	if len(plan.Projects) > 0 || plan.Remote {
		a.ok("Would forget %s on this machine", count(len(plan.Projects), "project"))
	}
	if plan.Remote {
		a.ok("Would empty your private repository, with its history")
	}
	if on {
		a.ok("Would stop the background service")
	}
	return a.dry()
}

func (a *app) nothingToForget() {
	a.plain("No project is recorded on this machine, so there is nothing to forget")
}

// backgroundService returns the service, or nothing if there is none to care about. An
// error means that there is a definition, and no answer from the system.
func (a *app) backgroundService() (*service.Service, service.State, error) {
	s, err := service.For(a.home)
	if errors.Is(err, service.ErrUnsupported) {
		return nil, service.State{}, nil
	}
	if err != nil {
		return nil, service.State{}, err //nolint:wrapcheck // says what happened
	}
	st, err := s.State()
	if err != nil && !st.Installed {
		if _, _, unreadable := s.Ours(); unreadable == nil {
			return s, st, nil // should one run anyway, its lock tells
		}
	}
	return s, st, err //nolint:wrapcheck // says what happened
}

func mustBeOurs(s *service.Service) error {
	exists, ours, err := s.Ours()
	if err == nil && exists && !ours {
		err = fmt.Errorf("%s was not written by aimd; run `aimd service stop` first", s.Path())
	}
	return err //nolint:wrapcheck // says what happened
}

// stopFor stops the service for a reset. Its last save may have changed what the user
// was asked about. That makes no difference as long as nothing is emptied.
func (a *app) stopFor(e *engine.Engine, s *service.Service, plan engine.ResetPlan) (engine.ResetPlan, error) {
	if err := mustBeOurs(s); err != nil { // the question may have been open for long
		return plan, err
	}
	unsaved, err := a.turnOff(s)
	if err != nil {
		return plan, err
	}
	a.ok("The background service is off. `aimd service start` turns it on again")
	if unsaved != "" {
		return plan, fmt.Errorf("its last save failed: %s. Run `aimd save --all`, and then reset again", unsaved)
	}
	if plan.Remote {
		return plan, nil
	}
	now, err := e.PlanReset(false, false)
	if err != nil {
		return plan, err //nolint:wrapcheck // says what to do
	}
	same := slices.EqualFunc(plan.Projects, now.Projects, func(a, b engine.Known) bool {
		return a.Key == b.Key && a.Root == b.Root && slices.Equal(a.Tracked, b.Tracked) && slices.Equal(a.Except, b.Except)
	})
	if !same {
		return plan, nil // Reset will say so
	}
	return now, nil
}

func (a *app) confirmReset(plan engine.ResetPlan, on bool) (bool, error) {
	if !plan.Remote {
		question := fmt.Sprintf("Forget %s on this machine", count(len(plan.Projects), "project"))
		switch {
		case len(plan.Projects) == 0:
			return a.mustConfirm("Stop the background service?")
		case on:
			question += ", and stop the background service"
		}
		return a.mustConfirm(question + "? The files stay, and Git can see them afterwards")
	}
	c, err := home.LoadConfig(a.home)
	if err != nil {
		return false, fmt.Errorf("finding your private repository: %w", err)
	}
	address := redact.URL(c.Remote)
	a.warn("This deletes everything aimd saved in %s, for every machine and project, with all saved versions", address)
	if on {
		a.warn("It also stops the background service")
	}
	a.prompt("Type that address to go on: ")
	if line, ok := a.typed(); !ok || line != address {
		return false, errors.New("that is not the address; nothing was changed")
	}
	return true, nil
}

// forgotten prints what a reset did in the projects.
func (a *app) forgotten(r engine.ResetReport, planned int) {
	for _, name := range slices.Sorted(maps.Keys(r.Failed)) {
		a.bad("%s: %v", name, r.Failed[name])
	}
	shown, done := false, 0
	for _, f := range r.Forgotten {
		shown = shown || f.Shown
		if r.Failed[f.Project.Name] == nil {
			done++
		}
		a.attention(f)
	}
	if done > 0 && planned > 0 {
		a.ok("Forgot %s on this machine. All files stay where they are", count(done, "project"))
	}
	if shown {
		a.warn("Git can see them now. Check `git status` before `git add .`")
	}
}
