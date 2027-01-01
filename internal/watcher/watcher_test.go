package watcher

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/fsnotify/fsnotify"

	"github.com/CyberSecAuto-Labs/aimd/internal/history"
	"github.com/CyberSecAuto-Labs/aimd/internal/testkit"
)

// watched is a watcher at work on project folders, with a Save that only takes notes.
type watched struct {
	t    *testing.T
	root string
	w    *Watcher

	mu      sync.Mutex
	targets []Target
	saves   []string
	times   []time.Time
	fail    func(key string) error
	logs    []string
	stop    func() error
	ticks   chan time.Time // one sweep for each
}

const app = "app"

// never is longer than any test waits.
const never = time.Hour

func watch(t *testing.T, quiet, longest, sweep time.Duration, tracked ...string) *watched {
	t.Helper()
	return watchAfter(t, nil, quiet, longest, sweep, tracked...)
}

// watchAfter is watch with something to do before the watcher starts.
func watchAfter(t *testing.T, before func(f *watched), quiet, longest, sweep time.Duration, tracked ...string) *watched {
	t.Helper()
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	f := &watched{t: t, root: root, ticks: make(chan time.Time)}
	for _, p := range tracked {
		if strings.HasSuffix(p, "/") {
			f.mkdir(p)
		} else {
			f.write(p)
		}
	}
	f.targets = []Target{target(app, root, tracked...)}
	f.w, err = New(Config{Quiet: quiet, Longest: longest, Sweep: sweep,
		Projects: func() ([]Target, error) {
			f.mu.Lock()
			defer f.mu.Unlock()
			return slices.Clone(f.targets), nil
		},
		Save: func(key string) error {
			f.mu.Lock()
			defer f.mu.Unlock()
			f.saves, f.times = append(f.saves, key), append(f.times, time.Now())
			if f.fail != nil {
				return f.fail(key)
			}
			return nil
		},
		Log: func(s string) {
			f.mu.Lock()
			defer f.mu.Unlock()
			f.logs = append(f.logs, s)
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	if sweep == never {
		f.w.ticks = f.ticks
	}
	if before != nil {
		before(f)
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- f.w.Run(ctx) }()
	f.stop = sync.OnceValue(func() error {
		cancel()
		select {
		case err := <-done:
			return err
		case <-time.After(10 * time.Second):
			return errors.New("the watcher does not stop")
		}
	})
	t.Cleanup(func() { _ = f.stop() })
	return f
}

func target(key, root string, tracked ...string) Target {
	t := Target{Key: key, Root: root}
	for _, p := range tracked {
		t.Tracked = append(t.Tracked, history.Tracked{Path: strings.TrimSuffix(p, "/"), Dir: strings.HasSuffix(p, "/")})
	}
	return t
}

func (f *watched) path(rel string) string { return filepath.Join(f.root, rel) }

func (f *watched) mkdir(rel string) {
	f.t.Helper()
	if err := os.MkdirAll(f.path(rel), 0o755); err != nil {
		f.t.Fatal(err)
	}
}

func (f *watched) write(rel string) {
	f.t.Helper()
	f.mkdir(filepath.Dir(rel))
	if err := os.WriteFile(f.path(rel), []byte(time.Now().String()), 0o600); err != nil {
		f.t.Fatal(err)
	}
}

func (f *watched) count(key string) int {
	f.mu.Lock()
	defer f.mu.Unlock()
	n := 0
	for _, k := range f.saves {
		if k == key {
			n++
		}
	}
	return n
}

// wait waits until a project was saved n times in all.
func (f *watched) wait(key string, n int) {
	f.t.Helper()
	for end := time.Now().Add(10 * time.Second); f.count(key) < n; time.Sleep(5 * time.Millisecond) {
		if time.Now().After(end) {
			f.mu.Lock()
			defer f.mu.Unlock()
			f.t.Fatalf("%s was saved %d times, want %d; log: %q", key, slicesCount(f.saves, key), n, f.logs)
		}
	}
}

func slicesCount(all []string, s string) (n int) {
	for _, a := range all {
		if a == s {
			n++
		}
	}
	return n
}

// watching returns the watched folders. That of the project is always one of them.
func (f *watched) watching() []string { return slices.Sorted(slices.Values(f.w.fs.WatchList())) }

// calm fails if the project is saved again within a while.
func (f *watched) calm(key string) {
	f.t.Helper()
	n := f.count(key)
	time.Sleep(300 * time.Millisecond)
	if now := f.count(key); now != n {
		f.t.Errorf("%s was saved %d times more", key, now-n)
	}
}

const quick = 30 * time.Millisecond

func TestSavesOnStart(t *testing.T) {
	t.Parallel()
	f := watch(t, quick, never, never, "notes/", "AGENTS.md")
	f.wait(app, 1)
	f.calm(app)
}

func TestSavesAfterAChange(t *testing.T) {
	t.Parallel()
	for _, rel := range []string{"notes/a", "AGENTS.md", "docs/plan.md"} {
		f := watch(t, quick, never, never, "notes/", "AGENTS.md", "docs/plan.md")
		f.wait(app, 1)
		f.write(rel)
		f.wait(app, 2)
	}
}

func TestOtherFilesDoNotCount(t *testing.T) {
	t.Parallel()
	f := watch(t, quick, never, never, "notes/", "AGENTS.md")
	f.wait(app, 1)
	f.write("main.go")
	f.write("AGENTS.md.swp")
	f.write("notes-2/x")
	f.write("notes/.DS_Store")
	f.calm(app)
}

func TestSaveByRename(t *testing.T) {
	t.Parallel()
	f := watch(t, quick, never, never, "AGENTS.md")
	f.wait(app, 1)
	for n := 2; n < 5; n++ {
		f.write("tmp")
		if err := os.Rename(f.path("tmp"), f.path("AGENTS.md")); err != nil {
			t.Fatal(err)
		}
		f.wait(app, n)
		f.calm(app)
	}
}

func TestNewSubfolderIsWatched(t *testing.T) {
	t.Parallel()
	// Long enough for two folders and a file to count as one change on a busy machine.
	f := watch(t, 250*time.Millisecond, never, never, "notes/")
	f.wait(app, 1)
	f.write("notes/new/deep/a")
	f.wait(app, 2)
	f.calm(app)
	f.calm(app) // the time without changes is longer here
	n := f.count(app)
	f.write("notes/new/deep/a")
	f.wait(app, n+1)
}

// One sweep is enough to watch a folder that was moved away and made again.
func TestRecreatedFolderIsWatched(t *testing.T) {
	t.Parallel()
	f := watch(t, quick, never, never, "notes/")
	f.wait(app, 1)
	if err := os.Rename(f.path("notes"), f.path("away")); err != nil {
		t.Fatal(err)
	}
	f.mkdir("notes")
	f.sweep()
	n := f.count(app)
	f.write("notes/a")
	f.wait(app, n+1)
}

// Between two sweeps, a tracked folder can come back, or one that it is in.
func TestReturningFolderIsWatched(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		tracked, gone string
		atStart       bool
	}{
		{"notes/", "notes", true}, {"notes/", "notes", false},
		{"docs/deep/notes/", "docs", true}, {"docs/deep/notes/", "docs", false}, {"docs/deep/notes/", "docs/deep", false},
		{"docs/AGENTS.md", "docs", true}, {"docs/AGENTS.md", "docs", false},
	} {
		t.Run(fmt.Sprint(c), func(t *testing.T) {
			t.Parallel()
			leave := func(f *watched) {
				if err := os.Rename(f.path(c.gone), f.path("away")); err != nil {
					t.Fatal(err)
				}
			}
			file := c.tracked
			if strings.HasSuffix(file, "/") {
				file += "a"
			}
			f := watchAfter(t, func(f *watched) {
				if f.write(file); c.atStart {
					leave(f)
				}
			}, quick, never, never, c.tracked)
			f.wait(app, 1)
			if !c.atStart {
				leave(f)
				f.wait(app, 2)
			}
			f.settle()
			for range 2 { // as it comes back, and once it is there
				n := f.count(app)
				f.write(file)
				f.wait(app, n+1)
				f.settle()
			}
		})
	}
}

// A list that can be read again at the end is good enough.
func TestProjectsAreReadAtTheLastMoment(t *testing.T) {
	t.Parallel()
	busy, saves := true, 0
	w, err := New(Config{Quiet: quick, Longest: never, Sweep: never,
		Projects: func() ([]Target, error) {
			if busy {
				busy = false
				return nil, errors.New("busy store")
			}
			return []Target{target(app, t.TempDir())}, nil
		},
		Save: func(string) error { saves++; return nil },
	})
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 100*time.Millisecond)
	defer cancel()
	if err := w.Run(ctx); err != nil || saves != 1 {
		t.Errorf("Run = %v after %d saves", err, saves)
	}
}

// The news that a folder was moved away can come after a sweep has found the one that
// took its place.
func TestLateNewsAboutAFolder(t *testing.T) {
	t.Parallel()
	for _, tracked := range []string{"notes/", "sub/AGENTS.md"} {
		f := watch(t, quick, never, never, tracked, "other/")
		dir := filepath.Dir(tracked)
		if tracked == "notes/" {
			dir = "notes"
		}
		f.wait(app, 1)
		f.w.fs.Events <- fsnotify.Event{Name: f.path(dir), Op: fsnotify.Rename}
		f.write("other/x") // once this is saved, the news has been dealt with
		f.wait(app, 2)
		f.calm(app)
		n := f.count(app)
		f.write(filepath.Join(dir, "AGENTS.md"))
		f.wait(app, n+1)
	}
}

// sweep does one sweep and waits until all it leads to is over.
func (f *watched) sweep() {
	f.t.Helper()
	n := f.count(app)
	f.ticks <- time.Now()
	f.wait(app, n+1)
	f.settle()
}

// settle waits until nothing is saved any more. On a busy computer, the news about one
// change can come in parts, and lead to more than one save.
func (f *watched) settle() {
	f.t.Helper()
	end := time.Now().Add(10 * time.Second)
	for before := -1; before != f.count(app); time.Sleep(300 * time.Millisecond) {
		if before = f.count(app); time.Now().After(end) {
			f.t.Fatalf("%s is saved again and again: %d times", app, before)
		}
	}
}

func TestConstantEditsStillSave(t *testing.T) {
	t.Parallel()
	f := watch(t, 50*time.Millisecond, 200*time.Millisecond, never, "notes/")
	f.wait(app, 1)
	start := time.Now()
	for f.count(app) < 2 && time.Since(start) < 5*time.Second {
		f.write("notes/a")
		time.Sleep(10 * time.Millisecond)
	}
	f.wait(app, 2)
	f.mu.Lock()
	defer f.mu.Unlock()
	if d := f.times[1].Sub(start); d < 50*time.Millisecond || d > 400*time.Millisecond {
		t.Errorf("saved after %v", d)
	}
}

func TestBusyStoreRetries(t *testing.T) {
	t.Parallel()
	f := watch(t, quick, never, never, "notes/")
	f.wait(app, 1)
	f.mu.Lock()
	left := 3
	f.fail = func(string) error {
		if left--; left >= 0 {
			return errors.New("busy")
		}
		return nil
	}
	f.mu.Unlock()
	f.write("notes/a")
	f.wait(app, 5)
	f.calm(app)
	f.mu.Lock()
	defer f.mu.Unlock()
	if len(f.logs) != 1 || !strings.Contains(f.logs[0], "busy") { // not again for every try
		t.Errorf("log = %q", f.logs)
	}
}

func TestOverflowSchedulesEveryProject(t *testing.T) {
	t.Parallel()
	f := watchAfter(t, func(f *watched) {
		f.targets = append(f.targets, target("other", filepath.Dir(f.root)))
	}, quick, never, never, "notes/")
	f.wait(app, 1)
	f.wait("other", 1)
	f.w.fs.Errors <- fsnotify.ErrEventOverflow
	f.wait(app, 2)
	f.wait("other", 2)
	// Any other problem does not stop it either.
	f.w.fs.Errors <- errors.New("something else")
	f.wait(app, 3)
	f.wait("other", 3)
	f.calm(app)
	n := f.count(app)
	f.write("notes/a")
	f.wait(app, n+1)
}

func TestNewlyTrackedPathWithoutRestart(t *testing.T) {
	t.Parallel()
	f := watch(t, quick, never, never, "notes/")
	f.wait(app, 1)
	f.mkdir("more")
	f.mu.Lock()
	f.targets = []Target{target(app, f.root, "more/")}
	f.mu.Unlock()
	f.sweep()
	if watching := f.watching(); !slices.Equal(watching, []string{f.root, f.path("more")}) {
		t.Errorf("watching %q", watching)
	}
	n := f.count(app)
	f.write("notes/a")
	f.calm(app)
	f.write("more/a")
	f.wait(app, n+1)
}

func TestRemovedProjectIsNotTriedAgain(t *testing.T) {
	t.Parallel()
	f := watch(t, quick, never, never, "notes/")
	f.wait(app, 1)
	f.mu.Lock()
	f.targets = append(f.targets, target("other", f.root, "other/"))
	f.fail = func(key string) error {
		if key == app {
			return errors.New("not tracked")
		}
		return nil
	}
	f.mu.Unlock()
	f.write("notes/a")
	f.wait(app, 3) // it tries again and again
	f.mu.Lock()
	f.targets = f.targets[1:]
	f.mu.Unlock()
	f.ticks <- time.Now()
	f.wait("other", 1)
	time.Sleep(3 * quick)
	f.calm(app)
	if err := f.stop(); err != nil {
		t.Errorf("Run = %v, but the project is not there any more", err)
	}
}

// The folder above a tracked one has become a link to somewhere else.
func TestDoesNotFollowLinks(t *testing.T) {
	t.Parallel()
	f := watch(t, quick, never, never, "sub/notes/", "docs/plan.md")
	f.wait(app, 1)
	other, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(other, "notes/elsewhere"), 0o755); err != nil {
		t.Fatal(err)
	}
	for _, dir := range []string{"sub", "docs"} {
		if err := os.RemoveAll(f.path(dir)); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink(other, f.path(dir)); err != nil {
			t.Fatal(err)
		}
	}
	f.sweep()
	if got := f.watching(); !slices.Equal(got, []string{f.root}) {
		t.Errorf("watching %q", got)
	}
}

func TestChangedPermissionsCount(t *testing.T) {
	t.Parallel()
	f := watch(t, quick, never, never, "notes/", "notes/run.sh")
	f.wait(app, 1)
	f.calm(app)
	n := f.count(app)
	if err := os.Chmod(f.path("notes/run.sh"), 0o700); err != nil {
		t.Fatal(err)
	}
	f.wait(app, n+1)
}

// A save that hangs must not keep the computer from shutting down.
func TestStopDoesNotWaitForever(t *testing.T) {
	t.Parallel()
	free := make(chan struct{})
	t.Cleanup(func() { close(free) })
	f := watchAfter(t, func(f *watched) {
		f.w.cfg.Grace = 200 * time.Millisecond
		f.targets = append(f.targets, target("other", f.root))
		f.w.cfg.Save = func(key string) error {
			f.mu.Lock()
			f.saves = append(f.saves, key)
			f.mu.Unlock()
			<-free
			return nil
		}
	}, quick, never, never, "notes/")
	f.wait(app, 1)
	start := time.Now()
	err := f.stop()
	if err == nil || !strings.Contains(err.Error(), app) || !strings.Contains(err.Error(), "other") {
		t.Errorf("Run = %v, want both projects named", err)
	}
	if d := time.Since(start); d > 5*time.Second {
		t.Errorf("stopped after %v", d)
	}
	if n := f.count("other"); n != 0 {
		t.Errorf("another save was started")
	}
}

// What changed while the watcher was not running is saved when it starts.
func TestStartSavesWhatChangedMeanwhile(t *testing.T) {
	t.Parallel()
	w := testkit.NewWorld(t)
	w.Git.Write("notes/a", "first")
	w.Track(w.Git, "notes")
	w.Git.Write("notes/a", "second")
	e := w.Engine()
	saved := make(chan error, 1)
	wa, err := New(Config{Quiet: quick, Longest: never, Sweep: never,
		Projects: func() ([]Target, error) { return []Target{target(w.Git.Key, w.Git.Root, "notes/")}, nil },
		Save: func(string) error {
			_, err := e.Save(w.Project(e, w.Git), "save")
			saved <- err
			return err //nolint:wrapcheck // a test
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- wa.Run(ctx) }()
	if err := <-saved; err != nil {
		t.Error(err)
	}
	cancel()
	if err := <-done; err != nil {
		t.Error(err)
	}
	w.WantSaved(w.Git, map[string]string{"notes/a": "second"})
}

func TestSkipsWhatIsNeverSaved(t *testing.T) {
	t.Parallel()
	f := watch(t, quick, never, 100*time.Millisecond, "notes/")
	f.mkdir("notes/checkout/.git")
	f.mkdir("notes/checkout/src")
	f.mkdir("notes/untracked/deep")
	f.mu.Lock()
	f.targets[0].Except = []string{"notes/untracked"}
	f.mu.Unlock()
	if err := os.Symlink(t.TempDir(), f.path("notes/link")); err != nil {
		t.Fatal(err)
	}
	f.wait(app, 6)
	if got := f.watching(); !slices.Equal(got, []string{f.root, f.path("notes")}) {
		t.Errorf("watching %q", got)
	}
}

func TestStopSavesWhatIsPending(t *testing.T) {
	t.Parallel()
	f := watch(t, never, never, never, "notes/")
	f.wait(app, 1)
	f.write("notes/a")
	if err := f.stop(); err != nil {
		t.Error(err)
	}
	if n := f.count(app); n != 2 {
		t.Errorf("saved %d times, want 2", n)
	}

	f = watch(t, never, never, never, "notes/")
	f.wait(app, 1)
	f.mu.Lock()
	f.fail = func(string) error { return errors.New("no luck") }
	f.mu.Unlock()
	f.write("notes/a")
	if err := f.stop(); err == nil || !strings.Contains(err.Error(), "no luck") {
		t.Errorf("Run = %v, want the failed save", err)
	}
}

func TestOneSaveAtATime(t *testing.T) {
	t.Parallel()
	var mu sync.Mutex
	busy, most, saves := 0, 0, 0
	root := t.TempDir()
	var targets []Target
	for i := range 5 {
		targets = append(targets, target(fmt.Sprint(i), root))
	}
	w, err := New(Config{Quiet: time.Millisecond, Longest: never, Sweep: 20 * time.Millisecond,
		Projects: func() ([]Target, error) { return targets, nil },
		Save: func(string) error {
			mu.Lock()
			busy++
			most, saves = max(most, busy), saves+1
			mu.Unlock()
			time.Sleep(5 * time.Millisecond)
			mu.Lock()
			busy--
			mu.Unlock()
			return nil
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 300*time.Millisecond)
	defer cancel()
	if err := w.Run(ctx); err != nil {
		t.Error(err)
	}
	if most != 1 || saves < 5 {
		t.Errorf("%d saves, %d at the same time", saves, most)
	}
}

func TestProjectsCannotBeRead(t *testing.T) {
	t.Parallel()
	var logs []string
	w, err := New(Config{Quiet: quick, Longest: never, Sweep: 20 * time.Millisecond,
		Projects: func() ([]Target, error) { return nil, errors.New("busy store") },
		Save:     func(string) error { return nil },
		Log:      func(s string) { logs = append(logs, s) },
	})
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 100*time.Millisecond)
	defer cancel()
	// Nobody knows what was not saved.
	if err := w.Run(ctx); err == nil || !strings.Contains(err.Error(), "busy store") || len(logs) < 2 || !strings.Contains(logs[0], "busy store") {
		t.Errorf("Run = %v, log = %q", err, logs)
	}
}

func TestNewNeedsItsFunctions(t *testing.T) {
	t.Parallel()
	if _, err := New(Config{}); err == nil {
		t.Error("New accepted an empty Config")
	}
}

// The list of projects is read again when the file that says so changes, not only at
// the next sweep.
func TestChangedListIsReadAgain(t *testing.T) {
	t.Parallel()
	home := t.TempDir()
	changed := filepath.Join(home, "changed")
	note := func() {
		t.Helper()
		tmp := filepath.Join(home, "tmp")
		if err := errors.Join(os.WriteFile(tmp, []byte(time.Now().String()), 0o600), os.Rename(tmp, changed)); err != nil {
			t.Fatal(err)
		}
	}
	f := watchAfter(t, func(f *watched) { f.w.cfg.Changed = changed }, quick, never, never, "notes/")
	f.wait(app, 1)
	f.mkdir("more")
	f.mu.Lock()
	f.targets = append(f.targets, target("other", f.root, "more/"))
	f.mu.Unlock()
	note()
	f.wait("other", 1)
	n := f.count("other")
	f.write("more/x")
	f.wait("other", n+1)
	f.mu.Lock()
	f.targets[0] = target(app, f.root, "notes/", "AGENTS.md")
	f.mu.Unlock()
	if f.count(app) != 1 {
		t.Errorf("a project that did not change was saved %d times", f.count(app))
	}
	note()
	f.wait(app, 2)
	f.write("AGENTS.md")
	f.wait(app, 3)
	// Other files of aimd in that folder say nothing.
	if err := os.WriteFile(filepath.Join(home, "record.json"), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	f.calm(app)
}
