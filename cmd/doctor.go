package cmd

import (
	"errors"
	"os"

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
that no links of an old aimd are left. Also whether 'aimd service' works, if it is on.
This changes nothing.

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
		a.warn("your private repository cannot be reached: %s", oneLine(err.Error()))
	} else {
		a.ok("your private repository can be reached")
	}

	good := a.examineService()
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
	for _, k := range known {
		if k.Root == "" {
			continue
		}
		good = a.examine(e, k) && good
	}
	if err := a.storeStatus(e); err != nil {
		return err
	}
	if !good {
		return errProblems
	}
	a.ok("no problem found")
	return nil
}

// examineService checks the background service, if there is one.
func (a *app) examineService() bool {
	s, st, err1 := a.backgroundService()
	if err1 == nil && !st.Installed && !st.Running {
		return true
	}
	now, err2 := home.LoadRunning(a.home)
	if err := errors.Join(err1, err2); err != nil {
		a.bad("the background service: %s", oneLine(err.Error()))
		return false
	}
	_, gone := os.Stat(st.Program)
	switch {
	case st.Installed && gone != nil:
		a.bad("the background service runs %s, which is not there any more. Run `aimd service start`", st.Program)
	case !st.Running || st.PID != now.PID:
		a.bad("the background service does not run as it should. Its log says why: %s", logOf(s))
	case now.Problem != "":
		a.bad("the background service runs, but cannot save: %s", now.Problem)
	case !st.AtLogin:
		a.bad("the background service won't start at the next login. Run `aimd service start`")
	default:
		a.ok("the background service runs")
		return true
	}
	return false
}

// examine checks one project and reports whether nothing is broken.
func (a *app) examine(e *engine.Engine, k engine.Known) bool {
	// Links of an old aimd are the reason for most else, and can be there before
	// anything is tracked.
	links, err := e.OldLinks(k.Project)
	if err != nil {
		a.bad("%s: %v", k.Name, err)
		return false
	}
	for _, p := range links {
		a.bad("%s is a link into the store of an old aimd. Replace it with a copy of its file, then track that", p)
	}
	if k.Problem != nil {
		a.bad("%s: %v", k.Name, k.Problem)
		return false
	}
	st, err := e.Status(k.Project)
	if errors.Is(err, engine.ErrNotTracked) {
		a.notTracked(k.Name)
		return len(links) == 0
	}
	if err != nil {
		a.bad("%s: %v", k.Name, err)
		return false
	}
	visible := st.Visible
	st.Visible = nil // worse here than in status
	a.status(k.Name, st)
	for _, p := range visible {
		a.bad("%s can be seen by Git, because a rule in this project's .gitignore shows it. Change that rule", p)
	}
	return len(links)+len(visible) == 0
}
