package cmd

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"io"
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

	l := &watchLog{a: a, file: as.log, last: map[string]string{}, names: map[string]string{}}
	if as.on {
		l.alerts = newAlerts(a, func(err error) { l.note("", "", "notify", "no notification could be shown: "+oneLine(err.Error())) })
		l.out = a.outFile()
		go l.alerts.deliver(ctx)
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
		if as.on { // `aimd service stop` tells the user
			now := home.Running{PID: os.Getpid(), Version: buildInfo.version, Unsaved: oneLine(err.Error())}
			err = errors.Join(err, now.Save(a.home))
		}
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
		l.alerts.failing("", "", err)
		return nil, err
	}
	known, err := e.Projects()
	l.alerts.failing("", "", err)
	if err != nil {
		return nil, err //nolint:wrapcheck // says what to do
	}
	var targets []watcher.Target
	for _, k := range known {
		if k.Root == "" {
			continue
		}
		l.name(k.Key, k.Name)
		problem := ""
		if k.Problem != nil {
			problem = "not watched: " + k.Problem.Error()
		} else {
			targets = append(targets, watcher.Target{Key: k.Key, Root: k.Root, Tracked: k.Tracked, Except: k.Except})
		}
		if k.Problem != nil {
			l.alerts.failing(k.Key, k.Name, k.Problem)
		}
		l.note(k.Key, k.Name, "project", problem)
	}
	return targets, nil
}

// watchSave saves one project, and notes whether that worked.
func (a *app) watchSave(l *watchLog, key string) error {
	r, err := a.saveQuietly(l, key)
	problem := err
	for _, reasons := range []map[string]capture.Reason{r.Result.Held, r.Result.Skipped} {
		for _, why := range reasons {
			if problem == nil && (why == capture.Unreadable || why == capture.Changing) {
				problem = errors.New("a file cannot be read")
			}
		}
	}
	l.alerts.failing(key, l.name(key, ""), problem)
	return err
}

func (a *app) saveQuietly(l *watchLog, key string) (r engine.Report, err error) {
	e, err := a.quietEngine()
	if err != nil {
		return r, err
	}
	record, err := home.LoadRecord(a.home)
	if err != nil {
		return r, fmt.Errorf("finding the project: %w", err)
	}
	place, ok := record.Projects[key]
	if !ok {
		return r, nil // forgotten meanwhile
	}
	p, _, err := e.ProjectFor(place.Path)
	if err != nil {
		return r, err //nolint:wrapcheck // says what to do
	}
	r, err = e.Save(p, "save")
	if errors.Is(err, engine.ErrNotTracked) {
		return engine.Report{}, nil // removed meanwhile
	}
	if r.Result.Files != nil { // otherwise nobody knows more than before
		l.attention(p, r)
	}
	if what := changes(r.Result.Changed, r.Result.New, r.Result.Deleted); what != "" && r.Made {
		l.print(p.Name + ": saved " + what)
	}
	if err != nil {
		return r, err //nolint:wrapcheck // says what to do
	}
	push := ""
	switch r.Push {
	case history.Offline, history.Rejected:
		push = "saves stay on this machine for now: " + oneLine(r.PushProblem)
	case history.UnknownSaves:
		push = "not pushed: your private store has saves this machine doesn't know. Run `aimd save` in a terminal to decide"
	case history.Pushed, history.NothingToPush, history.NotPushed:
	}
	l.note("", "", "push", push)
	l.pushAlerts(e, r.Push)
	return r, nil
}

// attention prints what a save could not do as usual.
func (l *watchLog) attention(p engine.Project, r engine.Report) {
	held := ""
	if n := len(r.Result.Held) + len(r.Result.Skipped); n > 0 {
		held = files(n) + " not saved, `aimd status` says why"
	}
	l.note(p.Key, p.Name, "held", held)
	l.fileAlerts(p, r)
	for about, paths := range map[string][]string{
		"can be seen by Git, because a rule in this project's .gitignore shows it": r.Visible,
		"is already in this project's Git, so it can't be hidden":                  r.InGit,
	} {
		text := ""
		if len(paths) > 0 {
			text = list(paths) + " " + about
		}
		l.note(p.Key, p.Name, about, text)
	}
	var moved []string
	for _, m := range r.Moves {
		moved = append(moved, movedText(m))
	}
	l.note(p.Key, p.Name, "moved", strings.Join(moved, "; "))
	exposed := ""
	if len(r.Exposed) > 0 {
		exposed = list(r.Exposed) + " " + exposedText
	}
	l.note(p.Key, p.Name, "exposed", exposed)
	l.note(p.Key, p.Name, "warnings", strings.Join(r.Warnings, "; "))
	var kept []string
	for _, k := range r.Kept {
		kept = append(kept, k.Where)
	}
	text := ""
	if len(kept) > 0 {
		text = "edits that came in during a restore are not saved. They are in " + list(kept)
	}
	l.note(p.Key, p.Name, "kept", text)
}

// fileAlerts shows what the user has to decide or repair in a project.
func (l *watchLog) fileAlerts(p engine.Project, r engine.Report) {
	var ask []string
	for path, why := range r.Result.Held {
		if why == capture.Deleted || why == capture.LikelySecret {
			ask = append(ask, path)
		}
	}
	need := map[bool]string{true: "needs", false: "need"}[len(ask) == 1]
	l.alerts.about("held "+p.Key, fmt.Sprintf("%s: %s %s an answer. Run `aimd save` there", p.Name, files(len(ask)), need), ask...)
	var moved []string
	for _, m := range r.Moves {
		moved = append(moved, m.To.Path)
	}
	l.alerts.about("moved "+p.Key, p.Name+": something private was renamed, and Git can see it. Run `aimd save` there", moved...)
	l.alerts.about("seen "+p.Key, p.Name+": Git can see a private file. Run `aimd status` there", slices.Concat(r.Visible, r.InGit, r.Exposed)...)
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
		since, err := e.Store.PendingSince()
		switch {
		case err != nil:
		case since.IsZero() || l.a.Now().Sub(since) < unpushedLimit:
			l.alerts.about(waiting, "")
		default:
			l.alerts.about(waiting, "Nothing could be pushed for a day. Run `aimd save` to see why", "it")
		}
	case history.NotPushed:
	}
}

// watchLog prints lines with the time, and lasting problems only once.
type watchLog struct {
	a      *app
	file   string   // where the lines end up, "" if that is not known
	out    *os.File // the same file, as the system opened it
	alerts *alerts  // nil in a terminal

	mu    sync.Mutex
	last  map[string]string
	names map[string]string // of the projects, by key
	trim  string            // why the log could not be kept small
}

func (l *watchLog) print(s string) {
	l.mu.Lock()
	defer l.mu.Unlock()
	line := func(s string) {
		_, _ = fmt.Fprintln(l.a.Out, time.Now().Format("15:04:05")+" "+output.Line(s))
	}
	if l.file != "" && l.out != nil {
		if err := home.TrimLog(l.out, l.file, logLimit); err != nil && err.Error() != l.trim {
			l.trim = err.Error()
			line("keeping this log small: " + l.trim)
		}
	}
	line(s)
}

// note prints text when it differs from the last one about the same thing. Two projects
// can have the same name, so the key tells them apart.
func (l *watchLog) note(key, name, about, text string) {
	l.mu.Lock()
	same := l.last[about+" "+key] == text
	l.last[about+" "+key] = text
	l.mu.Unlock()
	if same || text == "" {
		return
	}
	if name != "" {
		text = name + ": " + text
	}
	l.print(text)
}

// name remembers the name of a project, or returns the one it had last.
func (l *watchLog) name(key, name string) string {
	l.mu.Lock()
	defer l.mu.Unlock()
	if name != "" {
		l.names[key] = name
	}
	return cmp.Or(l.names[key], key)
}

// outFile is the file that the output goes to, nil if it is something else.
func (a *app) outFile() *os.File {
	w := a.Out
	if u, ok := w.(interface{ Unwrap() io.Writer }); ok {
		w = u.Unwrap()
	}
	f, _ := w.(*os.File)
	return f
}
