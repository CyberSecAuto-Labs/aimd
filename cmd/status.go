package cmd

import (
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"

	"github.com/spf13/cobra"

	"github.com/CyberSecAuto-Labs/aimd/internal/capture"
	"github.com/CyberSecAuto-Labs/aimd/internal/engine"
)

func (a *app) statusCmd() *cobra.Command {
	var all bool
	c := &cobra.Command{
		Use:     "status",
		GroupID: "inspect",
		Short:   "Show what changed since the last save, and what needs attention",
		Long: `Compare the tracked files of this project with the last save. This changes nothing and
does not use the network: what is said about your private repository is as of the last
save.`,
		Args: cobra.NoArgs,
		RunE: func(*cobra.Command, []string) error {
			e, err := a.open()
			if err != nil {
				return err
			}
			if all {
				return a.statusAll(e)
			}
			p, _, err := e.ProjectFor(".")
			if err != nil {
				return err //nolint:wrapcheck // says what to do
			}
			st, err := e.Status(p)
			if errors.Is(err, engine.ErrNotTracked) {
				a.notTracked(p.Name)
				return a.storeStatus(e)
			}
			if err != nil {
				return err //nolint:wrapcheck // says what to do
			}
			a.status(p.Name, st)
			return a.storeStatus(e)
		},
	}
	c.Flags().BoolVar(&all, "all", false, "Show every project in one line each, or in full with -v")
	return c
}

func (a *app) statusAll(e *engine.Engine) error {
	known, err := e.Projects()
	if err != nil {
		return err //nolint:wrapcheck // says what to do
	}
	if len(known) == 0 {
		a.plain("No project is tracked yet. Run `aimd track <path>` in one to start.")
		return a.storeStatus(e)
	}
	for _, k := range known {
		st, err := engine.Status{}, k.Problem
		if err == nil {
			st, err = e.Status(k.Project)
		}
		switch what := summary(st); {
		case err != nil && k.Root == "":
			a.info("%s is not on this machine", k.Name)
		case err != nil:
			a.bad("%s: %v", k.Name, err)
		case a.verbose:
			a.status(k.Name, st)
			_, _ = fmt.Fprintln(a.Out)
		case what == "":
			a.ok("%s", k.Name)
		default:
			a.change("%s: %s", k.Name, what)
		}
	}
	return a.storeStatus(e)
}

// summary says in a few words what is not as it should be in one project.
func summary(st engine.Status) string {
	var parts []string
	if what := changes(st.Changed, st.New, st.Deleted); what != "" {
		parts = append(parts, what)
	}
	if n := len(st.Held) + len(st.Skipped); n > 0 {
		parts = append(parts, fmt.Sprintf("%d not saved", n))
	}
	if n := len(st.InGit) + len(st.Visible) + len(st.Exposed) + len(st.Moves) + len(st.OtherBranches) + len(st.Leftovers) + len(st.Warnings); n > 0 {
		parts = append(parts, count(n, "warning"))
	}
	return strings.Join(parts, ", ")
}

// status prints one project in full.
func (a *app) status(name string, st engine.Status) {
	var tracked []string
	for _, t := range st.Tracked {
		tracked = append(tracked, shown(t))
	}
	switch {
	case len(tracked) == 0:
		a.notTracked(name)
	case a.verbose:
		a.plain("%s: %s", name, strings.Join(tracked, ", "))
	default:
		a.plain("%s: %s", name, list(tracked))
	}
	for _, p := range st.Changed {
		a.change("%s changed", p)
	}
	for _, p := range st.New {
		a.change("%s is new", p)
	}
	for _, p := range st.Deleted {
		a.change("%s is deleted", p)
	}
	a.moves(st.Moves)
	a.held(st.Held)
	for _, p := range slices.Sorted(maps.Keys(st.Skipped)) {
		if why := st.Skipped[p]; why == capture.TooBig || why == capture.BadName || why == capture.Unreadable {
			a.warn("%s is not saved: %s", p, reason(why))
		} else {
			a.info("%s is not saved: %s", p, reason(why))
		}
	}
	a.visible(st.Visible, st.InGit)
	a.exposed(st.Exposed)
	a.otherBranches(st.OtherBranches)
	a.kept(st.Leftovers)
	for _, w := range st.Warnings {
		a.warn("%s", w)
	}
	if len(tracked) > 0 && len(st.Changed)+len(st.New)+len(st.Deleted)+len(st.Held) == 0 && st.Unpushed == 0 && !st.UnknownSaves {
		a.ok("%s is saved and pushed", everything(len(st.Skipped)+len(st.Leftovers)))
	}
}

// storeStatus prints what is the same for all projects, and can be so without any.
func (a *app) storeStatus(e *engine.Engine) error {
	unpushed, unknown, err := e.Store.Pending()
	if err != nil {
		return fmt.Errorf("comparing with your private repository: %w", err)
	}
	if unknown {
		a.warn("Your private store has saves this machine doesn't know. Run `aimd save` in a terminal to decide")
	}
	if unpushed > 0 {
		is := map[bool]string{true: "is", false: "are"}[unpushed == 1]
		a.warn("%s %s not pushed yet. The next save pushes everything", count(unpushed, "save"), is)
	}
	return nil
}
