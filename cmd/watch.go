package cmd

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"os"
	"os/signal"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/spf13/cobra"

	"github.com/CyberSecAuto-Labs/aimd/internal/engine"
	"github.com/CyberSecAuto-Labs/aimd/internal/history"
	"github.com/CyberSecAuto-Labs/aimd/internal/home"
	"github.com/CyberSecAuto-Labs/aimd/internal/lock"
	"github.com/CyberSecAuto-Labs/aimd/internal/output"
	"github.com/CyberSecAuto-Labs/aimd/internal/watcher"
)

func (a *app) watchCmd() *cobra.Command {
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
			return a.watch(c.Context())
		},
	}
	c.Flags().Bool("all", true, "")
	_ = c.Flags().MarkDeprecated("all", "aimd watch always watches every project")
	return c
}

func (a *app) watch(ctx context.Context) error {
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

	l := &watchLog{a: a, last: map[string]string{}}
	quiet := cmp.Or(a.Quiet, time.Minute)
	w, err := watcher.New(watcher.Config{
		Projects: func() ([]watcher.Target, error) { return a.targets(l) },
		Save:     func(key string) error { return a.watchSave(l, key) },
		Quiet:    quiet, Longest: cmp.Or(a.Longest, 10*time.Minute), Sweep: cmp.Or(a.Sweep, 15*time.Minute),
		Log: l.print,
	})
	if err != nil {
		return fmt.Errorf("starting to watch: %w", err)
	}
	ctx, stop := signal.NotifyContext(ctx, os.Interrupt, syscall.SIGTERM)
	defer stop()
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

// watchLog prints lines with the time, and lasting problems only once.
type watchLog struct {
	a    *app
	mu   sync.Mutex
	last map[string]string
}

func (l *watchLog) print(s string) {
	l.mu.Lock()
	defer l.mu.Unlock()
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
