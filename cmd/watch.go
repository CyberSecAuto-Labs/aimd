package cmd

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"os"
	"os/signal"
	"slices"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/spf13/cobra"

	"github.com/CyberSecAuto-Labs/aimd/internal/capture"
	"github.com/CyberSecAuto-Labs/aimd/internal/engine"
	"github.com/CyberSecAuto-Labs/aimd/internal/history"
	"github.com/CyberSecAuto-Labs/aimd/internal/home"
	"github.com/CyberSecAuto-Labs/aimd/internal/lock"
	"github.com/CyberSecAuto-Labs/aimd/internal/output"
	"github.com/CyberSecAuto-Labs/aimd/internal/watcher"
)

// logLimit is how big the log of the service gets. One older part is kept.
const logLimit = 1 << 20

func (a *app) watchCmd() *cobra.Command {
	var as asService
	c := &cobra.Command{
		Use:     "watch",
		GroupID: "saving",
		Short:   "Save every project by itself, some time after it changed",
		Long: `Save the tracked files of every project on this machine: once on start, then after a
minute without changes, or after ten minutes of constant ones. Several edits in that
time become one version.

It never asks. What needs an answer is left out, and 'aimd status' lists it. Stop it
with Ctrl-C, which saves what is still waiting.`,
		Args: cobra.NoArgs,
		RunE: func(c *cobra.Command, _ []string) error {
			return a.watch(c.Context(), as)
		},
	}
	c.Flags().Bool("all", true, "")
	_ = c.Flags().MarkDeprecated("all", "aimd watch always watches every project")
	c.Flags().BoolVar(&as.on, "service", false, "")
	c.Flags().StringVar(&as.log, "log", "", "")
	_ = c.Flags().MarkHidden("service")
	_ = c.Flags().MarkHidden("log")
	return c
}

// asService is how the background service runs aimd.
type asService struct {
	on  bool
	log string // the file that the output goes to, to keep it small
}

func (a *app) watch(ctx context.Context, as asService) error {
	if a.dryRun {
		return errors.New("`aimd watch` has no dry run; `aimd save --all --dry-run` shows what it would save")
	}
	if _, err := a.openToWrite(); err != nil {
		return err
	}
	// `aimd reset` refuses to run as long as this is held.
	presence, err := lock.AcquireWatchPresence(a.store)
	if err != nil {
		return fmt.Errorf("starting to watch: %w", err)
	}
	defer func() { _ = presence.Release() }()

	l := &watchLog{a: a, file: as.log, last: map[string]string{}}
	if as.on {
		l.alerts = newAlerts(a)
	}
	quiet := cmp.Or(a.Quiet, time.Minute)
	w, err := watcher.New(watcher.Config{
		Projects: func() ([]watcher.Target, error) { return a.targets(l) }, Changed: home.ChangedPath(a.home),
		Save:  func(key string) error { return a.watchSave(l, key) },
		Quiet: quiet, Longest: cmp.Or(a.Longest, 10*time.Minute), Sweep: cmp.Or(a.Sweep, 15*time.Minute),
		Log: l.print,
	})
	if err != nil {
		return fmt.Errorf("starting to watch: %w", err)
	}
	ctx, stop := signal.NotifyContext(ctx, os.Interrupt, syscall.SIGTERM)
	defer stop()
	if as.on {
		now := home.Running{PID: os.Getpid(), Version: buildInfo.version}
		if err := now.Save(a.home); err != nil {
			return fmt.Errorf("starting to watch: %w", err)
		}
		go a.untilReplaced(ctx, l, stop)
	}
	l.print(fmt.Sprintf("watching; a project is saved after %v without changes", quiet))
	err = w.Run(ctx)
	l.print("stopped")
	if err != nil {
		return fmt.Errorf("some changes are not saved: %w", err)
	}
	return nil
}

// quietEngine returns an engine that never asks. Each use gets its own, because
// saving and listing run side by side.
func (a *app) quietEngine() (*engine.Engine, error) {
	e, err := a.open()
	if err == nil {
		e.Store.Quiet = true
	}
	return e, err
}

func (a *app) targets(l *watchLog) ([]watcher.Target, error) {
	e, err := a.quietEngine()
	if err != nil {
		return nil, err
	}
	known, err := e.Projects()
	if err != nil {
		return nil, err //nolint:wrapcheck // says what to do
	}
	var targets []watcher.Target
	for _, k := range known {
		if k.Root == "" {
			continue
		}
		problem := ""
		if k.Problem != nil {
			problem = "not watched: " + k.Problem.Error()
		} else {
			targets = append(targets, watcher.Target{Key: k.Key, Root: k.Root, Tracked: k.Tracked, Except: k.Except})
		}
		if k.Problem != nil {
			l.alerts.failing(k.Name, k.Problem)
		}
		l.note(k.Name, "project", problem)
	}
	return targets, nil
}

func (a *app) watchSave(l *watchLog, key string) error {
	e, err := a.quietEngine()
	if err != nil {
		return err
	}
	record, err := home.LoadRecord(a.home)
	if err != nil {
		return fmt.Errorf("finding the project: %w", err)
	}
	place, ok := record.Projects[key]
	if !ok {
		return nil // forgotten meanwhile
	}
	p, _, err := e.ProjectFor(place.Path)
	if err != nil {
		return err //nolint:wrapcheck // says what to do
	}
	r, err := e.Save(p, "save")
	if errors.Is(err, engine.ErrNotTracked) {
		return nil // removed meanwhile
	}
	l.alerts.failing(p.Name, err)
	if what := changes(r.Result.Changed, r.Result.New, r.Result.Deleted); what != "" && r.Made {
		l.print(p.Name + ": saved " + what)
	}
	if err != nil {
		return err //nolint:wrapcheck // says what to do
	}
	push := ""
	switch r.Push {
	case history.Offline, history.Rejected:
		push = "saves stay on this machine for now: " + oneLine(r.PushProblem)
	case history.UnknownSaves:
		push = "not pushed: your private store has saves this machine doesn't know. Run `aimd save` in a terminal to decide"
	case history.Pushed, history.NothingToPush, history.NotPushed:
	}
	l.note("", "push", push)
	l.pushAlerts(e, r.Push)
	l.attention(p.Name, r)
	return nil
}

// attention prints what a save could not do as usual.
func (l *watchLog) attention(name string, r engine.Report) {
	held := ""
	if n := len(r.Result.Held) + len(r.Result.Skipped); n > 0 {
		held = files(n) + " not saved, `aimd status` says why"
	}
	l.note(name, "held", held)
	l.fileAlerts(name, r)
	for about, paths := range map[string][]string{
		"can be seen by Git, because a rule in this project's .gitignore shows it": r.Visible,
		"is already in this project's Git, so it can't be hidden":                  r.InGit,
	} {
		text := ""
		if len(paths) > 0 {
			text = list(paths) + " " + about
		}
		l.note(name, about, text)
	}
	l.note(name, "warnings", strings.Join(r.Warnings, "; "))
	var kept []string
	for _, k := range r.Kept {
		kept = append(kept, k.Where)
	}
	text := ""
	if len(kept) > 0 {
		text = "edits that came in during a restore are not saved. They are in " + list(kept)
	}
	l.note(name, "kept", text)
}

// fileAlerts shows what the user has to decide or repair in a project.
func (l *watchLog) fileAlerts(name string, r engine.Report) {
	var ask []string
	for p, why := range r.Result.Held {
		if why == capture.Deleted || why == capture.LikelySecret {
			ask = append(ask, p)
		}
	}
	need := map[bool]string{true: "needs", false: "need"}[len(ask) == 1]
	l.alerts.about("held "+name, fmt.Sprintf("%s: %s %s an answer. Run `aimd save` there", name, files(len(ask)), need), ask...)
	l.alerts.about("seen "+name, name+": Git can see a private file. Run `aimd status` there", slices.Concat(r.Visible, r.InGit)...)
}

// pushAlerts shows that saves stay on this machine. Being offline is normal, unless it
// lasts.
func (l *watchLog) pushAlerts(e *engine.Engine, state history.PushState) {
	const unknown, waiting = "unknown saves", "unpushed saves"
	switch state {
	case history.Pushed, history.NothingToPush:
		l.alerts.about(unknown, "")
		l.alerts.about(waiting, "")
	case history.UnknownSaves:
		l.alerts.about(unknown, "Saves are not pushed, because another machine saved something. Run `aimd save` to decide", "it")
	case history.Offline, history.Rejected:
		if since, err := e.Store.PendingSince(); err == nil && !since.IsZero() && l.a.Now().Sub(since) >= unpushedLimit {
			l.alerts.about(waiting, "Nothing could be pushed for a day. Run `aimd save` to see why", "it")
		}
	case history.NotPushed:
	}
}

// watchLog prints lines with the time, and lasting problems only once.
type watchLog struct {
	a      *app
	file   string  // where the lines end up, "" if that is not known
	alerts *alerts // nil in a terminal
	mu     sync.Mutex
	last   map[string]string
}

func (l *watchLog) print(s string) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.file != "" {
		_ = home.TrimLog(l.file, logLimit)
	}
	_, _ = fmt.Fprintln(l.a.Out, time.Now().Format("15:04:05")+" "+output.Line(s))
}

// note prints text when it differs from the last one about the same thing.
func (l *watchLog) note(name, about, text string) {
	l.mu.Lock()
	same := l.last[about+" "+name] == text
	l.last[about+" "+name] = text
	l.mu.Unlock()
	if same || text == "" {
		return
	}
	if name != "" {
		text = name + ": " + text
	}
	l.print(text)
}
