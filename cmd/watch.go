package cmd

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"io"
	"maps"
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
	var check bool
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
			if check {
				return a.checkWatch()
			}
			return a.watch(c.Context(), as)
		},
	}
	c.Flags().Bool("all", true, "")
	_ = c.Flags().MarkDeprecated("all", "aimd watch always watches every project")
	c.Flags().BoolVar(&as.on, "service", false, "")
	c.Flags().StringVar(&as.log, "log", "", "")
	c.Flags().BoolVar(&check, "check", false, "")
	_ = c.Flags().MarkHidden("service")
	_ = c.Flags().MarkHidden("log")
	_ = c.Flags().MarkHidden("check")
	return c
}

// asService is how the background service runs aimd.
type asService struct {
	on  bool
	log string // the file that the output goes to, to keep it small
}

// checkWatch is what the running service asks a new version of aimd before it makes way.
func (a *app) checkWatch() error {
	e, err := a.quietEngine()
	if err != nil {
		return err
	}
	if _, err := e.Projects(); err != nil {
		return err //nolint:wrapcheck // says what to do
	}
	a.plain("aimd can watch")
	return nil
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

	l := &watchLog{a: a, file: as.log, last: map[string]string{}, names: map[string]string{}, unread: map[string]bool{}}
	if as.on {
		l.service = &home.Running{PID: os.Getpid(), Version: buildInfo.version}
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
		go a.untilReplaced(ctx, l, stop)
	}
	l.print(fmt.Sprintf("watching; a project is saved after %v without changes", quiet))
	err = errors.Join(w.Run(ctx), l.unreadable())
	l.print("stopped")
	if err != nil {
		return fmt.Errorf("some changes are not saved: %w", errors.Join(err, l.ended(err)))
	}
	return nil
}

// unsent stands for what earlier commands left to push, when there is no project whose
// saves would do that.
const unsent = "earlier saves"

// quietEngine returns an engine that never asks. Each use gets its own, because
// saving and listing run side by side.
func (a *app) quietEngine() (*engine.Engine, error) {
	e, err := a.open()
	if err == nil {
		e.Store.Quiet = true
	}
	return e, err
}

// errLost means that aimd does not know any more where the projects are.
var errLost = errors.New("the list of projects on this machine (record.json) is gone. Run `aimd relocate` in each project")

func (a *app) projects() (*engine.Engine, []engine.Known, error) {
	e, err := a.quietEngine()
	if err != nil {
		return nil, nil, err
	}
	known, err := e.Projects()
	if err == nil && len(known) > 0 && !home.HasRecord(a.home) {
		err = errLost
	}
	return e, known, err //nolint:wrapcheck // says what to do
}

func (a *app) targets(l *watchLog) ([]watcher.Target, error) {
	e, known, err := a.projects()
	l.alerts.failing("", "", err)
	l.listed(err)
	if err != nil {
		return nil, err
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
	l.keep(targets)
	if len(targets) == 0 {
		if since, err := e.Store.PendingSince(); err != nil || !since.IsZero() {
			targets = append(targets, watcher.Target{Key: unsent})
		}
	}
	return targets, nil
}

// watchSave saves one project, and notes whether that worked.
func (a *app) watchSave(l *watchLog, key string) error {
	if key == unsent {
		err := a.sendRest(l)
		l.alerts.failing(key, "", err)
		return err
	}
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
	// Trying again soon is of no use then. But it must not be forgotten at the end.
	l.mu.Lock()
	l.unread[key] = err == nil && problem != nil
	l.mu.Unlock()
	return err
}

// sendRest pushes what is left when no project can be saved.
func (a *app) sendRest(l *watchLog) error {
	e, err := a.quietEngine()
	if err != nil {
		return err
	}
	r, err := e.Publish()
	if err != nil {
		return err //nolint:wrapcheck // says what to do
	}
	l.pushed(e, r)
	return nil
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
		if !home.HasRecord(a.home) {
			return r, errLost
		}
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
	l.pushed(e, r)
	return r, nil
}

// pushed prints whether the saves left this machine.
func (l *watchLog) pushed(e *engine.Engine, r engine.Report) {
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

	mu     sync.Mutex
	last   map[string]string
	names  map[string]string // of the projects, by key
	unread map[string]bool   // the projects whose last save left out an unreadable file
	trim   string            // why the log could not be kept small

	telling sync.Mutex
	service *home.Running // what `aimd service` is told, nil in a terminal
	told    bool
}

// listed tells `aimd service` whether the projects are known. The first time, that also
// says that the service is at work.
func (l *watchLog) listed(problem error) {
	l.telling.Lock()
	defer l.telling.Unlock()
	now := ""
	if problem != nil {
		now = oneLine(problem.Error())
	}
	if l.service == nil || l.service.Unsaved != "" || l.told && l.service.Problem == now {
		return
	}
	l.service.Problem = now
	err := l.service.Save(l.a.home)
	l.told = err == nil
	if err != nil {
		l.note("", "", "telling", "`aimd service status` cannot know how this goes: "+oneLine(err.Error()))
	}
}

// ended tells `aimd service stop` why the last save failed.
func (l *watchLog) ended(why error) error {
	l.telling.Lock()
	defer l.telling.Unlock()
	if l.service == nil {
		return nil
	}
	l.service.Unsaved = oneLine(why.Error())
	return l.service.Save(l.a.home) //nolint:wrapcheck // says what happened
}

// keep forgets the trouble with projects that are not watched any more.
func (l *watchLog) keep(targets []watcher.Target) {
	l.mu.Lock()
	defer l.mu.Unlock()
	maps.DeleteFunc(l.unread, func(key string, _ bool) bool {
		return !slices.ContainsFunc(targets, func(t watcher.Target) bool { return t.Key == key })
	})
}

// unreadable returns an error if files were left out of the last saves.
func (l *watchLog) unreadable() error {
	l.mu.Lock()
	defer l.mu.Unlock()
	var names []string
	for key, unread := range l.unread {
		if unread {
			names = append(names, cmp.Or(l.names[key], key))
		}
	}
	if len(names) == 0 {
		return nil
	}
	slices.Sort(names)
	return fmt.Errorf("a file cannot be read in: %s", strings.Join(names, ", "))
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
