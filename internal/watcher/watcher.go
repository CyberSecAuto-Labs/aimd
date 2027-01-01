package watcher

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"os"
	"path"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/fsnotify/fsnotify"

	"github.com/CyberSecAuto-Labs/aimd/internal/capture"
	"github.com/CyberSecAuto-Labs/aimd/internal/history"
	"github.com/CyberSecAuto-Labs/aimd/internal/projfs"
)

// Config says what to watch and what to do about it.
type Config struct {
	// Projects returns what to watch. It is read again on every sweep.
	Projects func() ([]Target, error)
	// Changed is a file that changes when Projects has something new, "" for none.
	Changed string
	// Save saves one project. It is never called twice at a time. After an error it is
	// called again later.
	Save func(key string) error
	// Quiet is how long a project must not change before it is saved, Longest how long
	// it can wait during constant changes. Every Sweep, all projects are saved, because
	// changes can be missed.
	Quiet, Longest, Sweep time.Duration
	// Grace is how long Run may still save after its context ended, 15 seconds if zero.
	Grace time.Duration
	Log   func(string) // may be nil
}

// Target is a project to watch.
type Target struct {
	Key, Root string
	Tracked   []history.Tracked
	Except    []string // untracked inside tracked folders
}

// Watcher saves projects some time after they changed. What it notices only decides
// when to save, never what: a save looks at everything itself.
type Watcher struct {
	cfg  Config
	fs   *fsnotify.Watcher
	wait *Debouncer
	todo *todo

	ticks <-chan time.Time // for tests, instead of Sweep
	// Used by Run only.
	targets []Target
	folders map[string]fs.FileInfo // the watched folders, and which ones they were
	gone    map[string]bool        // folders that were watched until they went away
	unknown error                  // why the list of projects could not be read last time
	missed  bool                   // a folder could not be watched
}

// New returns a watcher that starts with Run.
func New(cfg Config) (*Watcher, error) {
	if cfg.Projects == nil || cfg.Save == nil || cfg.Sweep <= 0 {
		return nil, errors.New("the watcher needs projects, a way to save them, and a time between sweeps")
	}
	if cfg.Grace <= 0 {
		cfg.Grace = 15 * time.Second
	}
	if cfg.Log == nil {
		cfg.Log = func(string) {}
	}
	notify, err := fsnotify.NewWatcher()
	if err != nil {
		return nil, fmt.Errorf("watching folders: %w", err)
	}
	w := &Watcher{cfg: cfg, fs: notify, todo: newTodo(), folders: map[string]fs.FileInfo{}, gone: map[string]bool{}}
	w.wait = NewDebouncer(cfg.Quiet, cfg.Longest, w.todo.add)
	return w, nil
}

// Run saves every project, then watches until ctx ends. Then it saves what has
// changed since, and returns an error if that did not work, or takes too long. A save
// that is still going on is left alone: it may be stopped at any point.
func (w *Watcher) Run(ctx context.Context) error {
	done := make(chan error, 1)
	go func() { done <- w.run(ctx) }()
	select {
	case err := <-done:
		return err
	case <-ctx.Done():
	}
	select {
	case err := <-done:
		return err
	case <-time.After(w.cfg.Grace):
		left := append(w.wait.Pending(), w.todo.abandon()...)
		slices.Sort(left)
		return fmt.Errorf("stopped before these projects were saved: %s", strings.Join(slices.Compact(left), ", "))
	}
}

func (w *Watcher) run(ctx context.Context) error {
	defer func() { _ = w.fs.Close() }()
	var failed error
	saved := make(chan struct{})
	go func() {
		defer close(saved)
		failed = w.save()
	}()

	if w.cfg.Changed != "" {
		// Its folder, because the file is replaced each time.
		if err := w.fs.Add(filepath.Dir(w.cfg.Changed)); err != nil {
			w.cfg.Log(fmt.Sprintf("new projects are only noticed every %v: %v", w.cfg.Sweep, err))
		}
	}
	w.sweep()
	ticks := w.ticks
	if ticks == nil {
		tick := time.NewTicker(w.cfg.Sweep)
		defer tick.Stop()
		ticks = tick.C
	}
	for ctx.Err() == nil {
		select {
		case <-ctx.Done():
		case <-ticks:
			w.sweep()
		case e := <-w.fs.Events:
			w.event(e)
		case err := <-w.fs.Errors:
			w.problem(err)
		}
	}

	// The last changes may still be on their way.
	for late := time.After(100 * time.Millisecond); late != nil; {
		select {
		case e := <-w.fs.Events:
			w.event(e)
		case err := <-w.fs.Errors:
			w.problem(err)
		case <-late:
			late = nil
		}
	}
	if w.unknown != nil {
		w.sweep() // the last chance
	}
	w.todo.lastRound()
	w.wait.Flush()
	if w.missed {
		for _, t := range w.targets {
			w.todo.add(t.Key)
		}
	}
	w.todo.close()
	<-saved
	if w.unknown != nil {
		failed = errors.Join(failed, fmt.Errorf("reading the list of projects: %w", w.unknown))
	}
	return failed
}

// save works through the to-do list, one project at a time.
func (w *Watcher) save() error {
	var failed error
	logged := map[string]string{} // so that a lasting problem is not logged at every try
	for {
		key, ok := w.todo.next()
		if !ok {
			return failed
		}
		err := w.cfg.Save(key)
		if err == nil {
			delete(logged, key)
			continue
		}
		if again, wanted := w.todo.again(key, func() { w.wait.Trigger(key) }); !wanted {
			delete(logged, key)
		} else if !again {
			failed = errors.Join(failed, fmt.Errorf("saving %s: %w", key, err))
		} else if logged[key] != err.Error() {
			logged[key] = err.Error()
			w.cfg.Log(fmt.Sprintf("saving %s failed, trying again soon: %v", key, err))
		}
	}
}

// sweep renews the watches, then saves every project. In this order, nothing that
// changes in between is missed.
func (w *Watcher) sweep() {
	w.renew()
	for _, t := range w.targets {
		w.todo.add(t.Key)
	}
}

// problem deals with an error of the event system. Events may be lost, so every
// project counts as changed.
func (w *Watcher) problem(err error) {
	if !errors.Is(err, fsnotify.ErrEventOverflow) {
		w.cfg.Log("watching for changes: " + err.Error())
	}
	w.renew()
	for _, t := range w.targets {
		w.wait.Trigger(t.Key)
	}
}

// renew reads the list of projects and watches their folders. A folder that was
// moved away and made again has lost its watch.
func (w *Watcher) renew() {
	targets, err := w.cfg.Projects()
	w.unknown = err
	if err != nil {
		w.cfg.Log("reading the list of projects: " + err.Error())
		targets = w.targets
	} else {
		w.todo.only(targets)
	}
	w.targets = targets
	w.rewatch()
}

// reread reads the list of projects again, and has those saved that are new or have
// other paths now.
func (w *Watcher) reread() {
	before := w.targets
	w.renew()
	for _, t := range w.targets {
		if !slices.ContainsFunc(before, func(old Target) bool { return reflect.DeepEqual(old, t) }) {
			w.wait.Trigger(t.Key)
		}
	}
}

// rewatch watches the folders of the known projects, and no others.
func (w *Watcher) rewatch() {
	w.missed = false
	wanted := map[string]bool{}
	for _, t := range w.targets {
		for _, tracked := range t.Tracked {
			w.above(t.Root, tracked.Path, wanted)
			if tracked.Dir { // after those above, so that it cannot appear unnoticed
				w.tree(t, filepath.Join(t.Root, filepath.FromSlash(tracked.Path)), wanted)
			}
		}
	}
	for _, dir := range slices.Collect(maps.Keys(w.folders)) {
		if !wanted[dir] {
			w.forget(dir)
		}
	}
}

// above watches the folders from root to the one that rel is in, as far as they exist.
// They tell when the next one comes back, or goes away with all that is in it.
func (w *Watcher) above(root, rel string, wanted map[string]bool) {
	dir := root
	w.watch(dir, wanted)
	for _, name := range strings.Split(path.Dir(rel), "/") {
		if dir = filepath.Join(dir, name); !wanted[dir] {
			w.watch(dir, wanted)
		}
		if !wanted[dir] { // also if it is a symlink: a save does not follow those
			return
		}
	}
}

// tree watches dir and the folders below it, except those that are never saved.
func (w *Watcher) tree(t Target, dir string, wanted map[string]bool) {
	if !reachable(t.Root, dir) {
		return
	}
	_ = filepath.WalkDir(dir, func(p string, d fs.DirEntry, err error) error {
		if err != nil || !d.IsDir() {
			return nil //nolint:nilerr // a save reports what cannot be read
		}
		if _, saved := t.has(p); !saved {
			return fs.SkipDir
		}
		if p != t.Root && isCheckout(p) {
			return fs.SkipDir
		}
		w.watch(p, wanted)
		return nil
	})
}

// reachable reports whether no folder from root to dir is a symlink. A save does not
// follow those, and what is behind them is none of aimd's business.
func reachable(root, dir string) bool {
	for ; dir != root; dir = filepath.Dir(dir) {
		if fi, err := os.Lstat(dir); err != nil || !fi.IsDir() || dir == filepath.Dir(dir) {
			return false
		}
	}
	return true
}

func (w *Watcher) watch(dir string, wanted map[string]bool) {
	if wanted[dir] {
		return
	}
	now, err := os.Lstat(dir)
	if err != nil || !now.IsDir() {
		return
	}
	wanted[dir] = true
	if old, ok := w.folders[dir]; ok {
		if os.SameFile(old, now) {
			return
		}
		w.forget(dir)
	}
	err = w.fs.Add(dir)
	if err == nil && w.gone[dir] {
		// On macOS, the files of the folder that was here are still watched, instead of
		// those with the same names now. Only this ends that.
		err = errors.Join(w.fs.Remove(dir), w.fs.Add(dir))
	}
	if err != nil {
		w.missed = true
		w.cfg.Log(fmt.Sprintf("changes in %s are only saved every %v: %v", dir, w.cfg.Sweep, err))
		return
	}
	w.folders[dir] = now
	delete(w.gone, dir)
}

func (w *Watcher) forget(dir string) {
	_ = w.fs.Remove(dir) // most likely it is gone already
	delete(w.folders, dir)
}

func (w *Watcher) event(e fsnotify.Event) {
	if e.Name == w.cfg.Changed && !e.Has(fsnotify.Remove|fsnotify.Rename) {
		w.reread()
		return
	}
	if e.Has(fsnotify.Rename | fsnotify.Remove) {
		if _, ok := w.folders[e.Name]; ok {
			w.forget(e.Name)
			w.gone[e.Name] = true
			// The news may be old, and another folder there and watched by now. Its
			// watch has just been dropped, or is of no use any more.
			if _, err := os.Lstat(e.Name); err == nil {
				w.rewatch()
			}
		}
	}
	again := e.Has(fsnotify.Create | fsnotify.Rename | fsnotify.Remove)
	if again && slices.ContainsFunc(w.targets, func(t Target) bool { return t.leadsTo(e.Name) }) {
		w.rewatch()
	}
	for _, t := range w.targets {
		inFolder, saved := t.has(e.Name)
		if !saved && (!again || !t.leadsTo(e.Name)) {
			continue
		}
		if inFolder && e.Has(fsnotify.Create) {
			w.tree(t, e.Name, map[string]bool{})
		}
		w.wait.Trigger(t.Key)
	}
}

// has reports whether the file at full belongs to what is saved of a project, and
// whether that is because of a tracked folder.
func (t Target) has(full string) (inFolder, saved bool) {
	rel, err := filepath.Rel(t.Root, full)
	if err != nil {
		return false, false
	}
	rel = filepath.ToSlash(rel)
	if capture.Ignorable(rel) || slices.ContainsFunc(t.Except, func(x string) bool { return below(rel, x) }) {
		return false, false
	}
	for _, tracked := range t.Tracked {
		if below(rel, tracked.Path) {
			inFolder, saved = inFolder || tracked.Dir, true
		}
	}
	return inFolder, saved
}

// leadsTo reports whether something tracked is below full, in this project.
func (t Target) leadsTo(full string) bool {
	rel, err := filepath.Rel(t.Root, full)
	if err != nil || rel == "." {
		return false
	}
	rel = filepath.ToSlash(rel)
	return slices.ContainsFunc(t.Tracked, func(tracked history.Tracked) bool {
		return below(tracked.Path, rel) && (tracked.Dir || !below(rel, tracked.Path))
	})
}

func below(p, dir string) bool {
	if projfs.FoldsNames {
		p, dir = projfs.Fold(p), projfs.Fold(dir)
	}
	return p == dir || strings.HasPrefix(p, dir+"/")
}

func isCheckout(dir string) bool {
	_, err := os.Lstat(filepath.Join(dir, ".git"))
	return err == nil
}

// todo is the list of projects to save, in order and without repeats.
type todo struct {
	mu           sync.Mutex
	changed      *sync.Cond
	keys         []string
	saving       string          // the project that next returned
	wanted       map[string]bool // the projects there are, nil if not known yet
	last, closed bool
}

func newTodo() *todo {
	q := &todo{}
	q.changed = sync.NewCond(&q.mu)
	return q
}

func (q *todo) add(key string) {
	q.mu.Lock()
	defer q.mu.Unlock()
	if q.has(key) && !slices.Contains(q.keys, key) {
		q.keys = append(q.keys, key)
		q.changed.Signal()
	}
}

func (q *todo) has(key string) bool { return q.wanted == nil || q.wanted[key] }

// only drops all projects that are not among these.
func (q *todo) only(targets []Target) {
	q.mu.Lock()
	defer q.mu.Unlock()
	q.wanted = map[string]bool{}
	for _, t := range targets {
		q.wanted[t.Key] = true
	}
	q.keys = slices.DeleteFunc(q.keys, func(key string) bool { return !q.wanted[key] })
}

// abandon empties the list and returns what was on it or is being saved.
func (q *todo) abandon() []string {
	q.mu.Lock()
	defer q.mu.Unlock()
	left := q.keys
	if q.saving != "" {
		left = append([]string{q.saving}, left...)
	}
	q.keys, q.wanted, q.closed = nil, map[string]bool{}, true
	q.changed.Broadcast()
	return left
}

// next waits for a project. ok is false once the list is closed and empty.
func (q *todo) next() (key string, ok bool) {
	q.mu.Lock()
	defer q.mu.Unlock()
	q.saving = ""
	for len(q.keys) == 0 {
		if q.closed {
			return "", false
		}
		q.changed.Wait()
	}
	q.saving, q.keys = q.keys[0], q.keys[1:]
	return q.saving, true
}

// again plans another try, unless this is the last round or the project is not
// wanted any more.
func (q *todo) again(key string, try func()) (again, wanted bool) {
	q.mu.Lock()
	defer q.mu.Unlock()
	if !q.has(key) {
		return false, false
	}
	if q.last {
		return false, true
	}
	try()
	return true, true
}

func (q *todo) lastRound() {
	q.mu.Lock()
	defer q.mu.Unlock()
	q.last = true
}

func (q *todo) close() {
	q.mu.Lock()
	defer q.mu.Unlock()
	q.closed = true
	q.changed.Broadcast()
}
