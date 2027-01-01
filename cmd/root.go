// Package cmd implements the aimd command-line interface. Commands read flags, ask
// questions and print; the work is done by the engine.
package cmd

import (
	"bufio"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"time"

	"github.com/spf13/cobra"

	"github.com/CyberSecAuto-Labs/aimd/internal/engine"
	"github.com/CyberSecAuto-Labs/aimd/internal/history"
	"github.com/CyberSecAuto-Labs/aimd/internal/home"
	"github.com/CyberSecAuto-Labs/aimd/internal/notify"
	"github.com/CyberSecAuto-Labs/aimd/internal/output"
)

// Env is what aimd is connected to.
type Env struct {
	In       io.Reader
	Out, Err io.Writer
	Terminal bool // somebody can see questions and answer them
	// Quiet, Longest and Sweep replace the usual times of `aimd watch`.
	Quiet, Longest, Sweep time.Duration
	// Notify shows a desktop notification, and Now is the clock behind them. They are
	// notify.Send and time.Now if nil.
	Notify func(title, text string) error
	Now    func() time.Time
	// Program is aimd as the service runs it, and LookEvery how often the service looks
	// for a new version there.
	Program   string
	LookEvery time.Duration
}

// app is one run of aimd.
type app struct {
	Env
	in *bufio.Reader

	home, store, machine string
	nameless             error // why there is no name of this machine
	dryRun, verbose, yes bool
	color                string
}

var buildInfo struct{ version, commit, date string }

// SetBuildInfo sets what `aimd --version` prints.
func SetBuildInfo(version, commit, date string) {
	buildInfo.version, buildInfo.commit, buildInfo.date = version, commit, date
}

// Execute runs aimd and exits with status 1 on an error.
func Execute() {
	stderr := output.NewSafeWriter(os.Stderr)
	root := New(Env{
		In: os.Stdin, Out: output.NewSafeWriter(os.Stdout), Err: stderr,
		Terminal: output.IsTerminal(os.Stdin) && output.IsTerminal(os.Stdout),
	})
	if err := root.Execute(); err != nil {
		_, _ = fmt.Fprintln(stderr, "Error: "+err.Error())
		os.Exit(1)
	}
}

// New returns the aimd command.
func New(env Env) *cobra.Command {
	a := &app{Env: env, in: bufio.NewReader(env.In)}
	if a.Notify == nil {
		a.Notify = notify.Send
	}
	if a.Now == nil {
		a.Now = time.Now
	}
	root := &cobra.Command{
		Use:   "aimd",
		Short: "Private AI context files for your projects",
		Long: `aimd saves files such as CLAUDE.md, AGENTS.md or a folder of notes in your own
private Git repository, with their history, and keeps them out of the project's
repository.

Tracked files stay ordinary files where they are. aimd hides them from the project's
Git with .git/info/exclude, and lets search tools find them with an .ignore file.`,
		SilenceUsage:  true,
		SilenceErrors: true, // Execute prints them
		PersistentPreRunE: func(*cobra.Command, []string) error {
			return a.prepare()
		},
	}
	if buildInfo.version != "" {
		root.Version = buildInfo.version
		root.SetVersionTemplate(fmt.Sprintf("aimd %s (commit %s, built %s)\n", buildInfo.version, buildInfo.commit, buildInfo.date))
	}
	root.SetIn(env.In)
	root.SetOut(env.Out)
	root.SetErr(env.Err)
	root.SetFlagErrorFunc(func(c *cobra.Command, err error) error {
		return fmt.Errorf("%w; see `%s --help`", err, c.CommandPath())
	})
	flags := root.PersistentFlags()
	flags.StringVar(&a.store, "store", "", "Folder of the private store (default: store in ~/.aimd, or in $AIMD_HOME)")
	flags.StringVar(&a.machine, "machine", "", "Name of this machine (default: the name saved by init)")
	flags.BoolVar(&a.dryRun, "dry-run", false, "Show what would happen, without changing anything")
	flags.BoolVarP(&a.verbose, "verbose", "v", false, "Show more details")
	flags.StringVar(&a.color, "color", "auto", "Colorize output: auto, always, or never")

	root.AddGroup(
		&cobra.Group{ID: "setup", Title: "Setup:"},
		&cobra.Group{ID: "tracking", Title: "Tracking:"},
		&cobra.Group{ID: "saving", Title: "Saving and restoring:"},
		&cobra.Group{ID: "inspect", Title: "Inspection:"},
	)
	root.AddCommand(a.initCmd(), a.relocateCmd(), a.trackCmd(), a.untrackCmd(), a.removeCmd(), a.resetCmd(),
		a.saveCmd(), a.restoreCmd(), a.watchCmd(), a.serviceCmd(), a.logCmd(), a.statusCmd(), a.doctorCmd(), syncCmd())
	return root
}

// prepare settles what every command needs.
func (a *app) prepare() (err error) {
	if err := output.SetMode(a.color); err != nil {
		return fmt.Errorf("configuring output: %w", err)
	}
	if a.home, err = home.Dir(); err != nil {
		return fmt.Errorf("finding aimd's folder: %w", err)
	}
	// Not every command needs it. The service can be stopped with a damaged config.
	if a.machine, err = home.Machine(a.machine); err != nil {
		a.nameless = fmt.Errorf("finding this machine's name: %w", err)
	}
	if a.store == "" {
		a.store = filepath.Join(a.home, "store")
	}
	if a.store, err = home.Abs(a.store); err != nil {
		return fmt.Errorf("finding the private store: %w", err)
	}
	return nil
}

// yesFlag adds --yes to a command that may ask.
func (a *app) yesFlag(c *cobra.Command) *cobra.Command {
	c.Flags().BoolVarP(&a.yes, "yes", "y", false, "Answer yes to every question")
	return c
}

// open returns an engine for commands that only look.
func (a *app) open() (*engine.Engine, error) {
	c, err := home.LoadConfig(a.home)
	if errors.Is(err, home.ErrNoConfig) {
		return nil, fmt.Errorf("%w; run `aimd init <url>` with the address of a private Git repository", err)
	}
	if err != nil {
		return nil, fmt.Errorf("starting aimd: %w", err)
	}
	if a.nameless != nil {
		return nil, a.nameless
	}
	s, err := history.Open(a.store, c.Remote)
	if errors.Is(err, history.ErrNoStore) {
		return nil, fmt.Errorf("%w; run `aimd init <url>`", err)
	}
	if err != nil {
		return nil, fmt.Errorf("opening the private store: %w", err)
	}
	return &engine.Engine{Home: a.home, Store: s, Machine: a.machine, DryRun: a.dryRun}, nil
}

// openToWrite returns an engine for commands that change something.
func (a *app) openToWrite() (*engine.Engine, error) {
	e, err := a.open()
	if err != nil {
		return nil, err
	}
	// A dry run asks nothing, but --yes answers all the same.
	if a.yes || a.Terminal && !a.dryRun {
		e.Ask = asker{a}
	}
	if a.dryRun {
		return e, nil
	}
	if err := home.Tighten(a.home, a.store); err != nil {
		return nil, fmt.Errorf("protecting your files: %w", err)
	}
	return e, nil
}

// syncCmd points at the command that took over.
func syncCmd() *cobra.Command {
	return &cobra.Command{
		Use: "sync", Hidden: true, DisableFlagParsing: true,
		RunE: func(*cobra.Command, []string) error {
			return errors.New("there is no `aimd sync` any more: use `aimd save`, which saves and pushes your files")
		},
	}
}
