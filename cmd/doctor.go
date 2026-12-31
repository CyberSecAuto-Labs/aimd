package cmd

import (
	"errors"

	"github.com/spf13/cobra"

	"github.com/CyberSecAuto-Labs/aimd/internal/engine"
	"github.com/CyberSecAuto-Labs/aimd/internal/home"
	"github.com/CyberSecAuto-Labs/aimd/internal/redact"
)

var errProblems = errors.New("doctor found problems, marked ✗ above")

func (a *app) doctorCmd() *cobra.Command {
	var all bool
	c := &cobra.Command{
		Use:     "doctor",
		GroupID: "inspect",
		Short:   "Check that everything works",
		Long: `Check your private store and repository, and the tracked files of this project: that
Git cannot see them, that search can find them, that nothing waits after a restore, and
that no links of an old aimd are left. This changes nothing.

It ends with an error if something is marked ✗, so scripts can use it.`,
		Args: cobra.NoArgs,
		RunE: func(*cobra.Command, []string) error {
			e, err := a.open()
			if err != nil {
				return err
			}
			return a.doctor(e, all)
		},
	}
	c.Flags().BoolVar(&all, "all", false, "Check every project on this machine")
	return c
}

func (a *app) doctor(e *engine.Engine, all bool) error {
	c, err := home.LoadConfig(a.home)
	if err != nil {
		return err //nolint:wrapcheck // open has just read it
	}
	a.ok("the private store is in order: %s", a.store)
	a.info("saves are pushed to %s", redact.URL(c.Remote))
	if err := e.Store.Reachable(); err != nil {
		a.warn("your private repository cannot be reached: %v", err)
	} else {
		a.ok("your private repository can be reached")
	}

	known, err := e.Projects()
	if err != nil {
		return err //nolint:wrapcheck // says what to do
	}
	if !all {
		p, _, err := e.ProjectFor(".")
		if err != nil {
			return err //nolint:wrapcheck // says what to do
		}
		known = []engine.Known{{Project: p}}
	}
	good := true
	var last engine.Status
	for _, k := range known {
		if k.Root == "" {
			continue
		}
		st, ok := a.examine(e, k)
		last, good = st, good && ok
	}
	a.storeStatus(last)
	if !good {
		return errProblems
	}
	a.ok("no problem found")
	return nil
}

// examine checks one project and reports whether nothing is broken.
func (a *app) examine(e *engine.Engine, k engine.Known) (engine.Status, bool) {
	// Links of an old aimd are the reason for most else, and can be there before
	// anything is tracked.
	links, err := e.OldLinks(k.Project)
	if err != nil {
		a.bad("%s: %v", k.Name, err)
		return engine.Status{}, false
	}
	for _, p := range links {
		a.bad("%s is a link into the store of an old aimd. Replace it with a copy of its file, then track that", p)
	}
	if k.Problem != nil {
		a.bad("%s: %v", k.Name, k.Problem)
		return engine.Status{}, false
	}
	st, err := e.Status(k.Project)
	if errors.Is(err, engine.ErrNotTracked) {
		a.notTracked(k.Project)
		return st, len(links) == 0
	}
	if err != nil {
		a.bad("%s: %v", k.Name, err)
		return st, false
	}
	visible := st.Visible
	st.Visible = nil // worse here than in status
	a.status(k.Name, st)
	for _, p := range visible {
		a.bad("%s can be seen by Git, because a rule in this project's .gitignore shows it. Change that rule", p)
	}
	return st, len(links)+len(visible) == 0
}
