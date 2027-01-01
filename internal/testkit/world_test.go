package testkit_test

import (
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/CyberSecAuto-Labs/aimd/internal/engine"
	"github.com/CyberSecAuto-Labs/aimd/internal/testkit"

	"github.com/CyberSecAuto-Labs/aimd/internal/lock"
)

var template = testkit.Template{Build: func(w *testkit.World) {
	w.Git.Write("a", "1")
	w.Plain.Write("n/b", "1")
	w.Track(w.Git, "a")
	w.Track(w.Plain, "n")
}}

// Copies of a world must work like the original and share nothing with it.
func TestTemplate(t *testing.T) {
	one, two := template.New(t), template.New(t)
	for _, w := range []*testkit.World{one, two} {
		w.WantSaved(w.Git, map[string]string{"a": "1"})
	}
	before := two.Git.Snapshot()
	one.Git.Write("a", "2")
	one.Plain.Remove("n/b")
	one.Plain.Write("n/c", "2")
	for _, f := range []*testkit.Folder{one.Git, one.Plain} {
		if r := one.Save(f); !r.Made || r.PushProblem != "" {
			t.Errorf("report = %+v", r)
		}
	}
	one.WantSaved(one.Git, map[string]string{"a": "2"})
	if got := one.Contents(one.Git, "a"); !slices.Equal(got, []string{"1", "2"}) {
		t.Errorf("a was saved with %q", got)
	}
	one.WantSaved(one.Plain, map[string]string{"n/c": "2"})
	two.WantSaved(two.Git, map[string]string{"a": "1"})
	two.WantSaved(two.Plain, map[string]string{"n/b": "1"})
	if !maps.Equal(before, two.Git.Snapshot()) || two.Git.Read("a") != "1" || one.Plain.Read("n/b") != "(missing)" {
		t.Error("the copies share files")
	}
	if got := testkit.BranchFiles(t, two.Remote, two.Git.Key); !maps.Equal(got, map[string]string{"a": "1"}) {
		t.Errorf("the other remote has %q", got)
	}
}

func TestDiff(t *testing.T) {
	a := map[string]string{"same": "1", "changed": "1", "gone": "1"}
	b := map[string]string{"same": "1", "changed": "2", "new": "1"}
	if got := testkit.Diff(a, b); !slices.Equal(got, []string{`changed: "1" became "2"`, `gone: "1" became ""`, `new: new, "1"`}) {
		t.Errorf("Diff = %q", got)
	}
}

func TestAtEveryStep(t *testing.T) {
	stopped := 0
	testkit.Crash{
		Setup: func(t *testing.T) *testkit.World {
			w := template.New(t)
			w.Git.Write("a", "2")
			return w
		},
		Op: func(w *testkit.World, e *engine.Engine) error {
			_, err := e.Save(w.Project(e, w.Git), "save")
			return err //nolint:wrapcheck // a test
		},
		Between: func(w *testkit.World) { w.Save(w.Plain) },
		Stopped: func(*testing.T, *testkit.World, string) { stopped++ },
		Check: func(t *testing.T, w *testkit.World, step string) {
			w.WantSaved(w.Git, map[string]string{"a": "2"})
			if step != "none" && stopped == 0 {
				t.Error("the operation was not stopped")
			}
		},
	}.AtEveryStep(t)
}

func TestSnapshot(t *testing.T) {
	w := testkit.NewWorld(t)
	w.Git.Write("d/run", "x")
	if err := os.Chmod(filepath.Join(w.Git.Root, "d/run"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("d/run", filepath.Join(w.Git.Root, "link")); err != nil {
		t.Fatal(err)
	}
	w.Git.Write(".git/aimd/kept", "y")
	got := w.Git.Snapshot()
	for name, want := range map[string]string{"d/run": "-rwx------ x", ".git/aimd/kept": "-rw------- y"} {
		if got[name] != want {
			t.Errorf("%s = %q, want %q", name, got[name], want)
		}
	}
	if !strings.HasSuffix(got["link"], " d/run") || got[".git/HEAD"] != "" || !strings.HasPrefix(got["d"], "d") {
		t.Errorf("snapshot = %q", got)
	}
}

func TestSaveElsewhere(t *testing.T) {
	t.Parallel()
	w := testkit.NewWorld(t)
	w.Git.Write("notes/a", "1")
	w.Track(w.Git, "notes")
	w.SaveElsewhere(w.Git, "notes/a", "2")
	if got := testkit.BranchFiles(t, w.Remote, w.Git.Key)["notes/a"]; got != "2" {
		t.Errorf("on the remote: %q", got)
	}
	w.WantSaved(w.Git, map[string]string{"notes/a": "1"})
}

func TestHoldWatch(t *testing.T) {
	t.Parallel()
	w := testkit.NewWorld(t)
	testkit.HoldWatch(t, w.StoreDir())
	if running, err := lock.WatchRunning(w.StoreDir()); err != nil || !running {
		t.Errorf("WatchRunning = %v, %v", running, err)
	}
}

func TestHoldLock(t *testing.T) {
	t.Parallel()
	w := template.New(t)
	testkit.HoldLock(t, w.StoreDir())
	e := w.Engine()
	e.LockWait = time.Millisecond
	if _, err := e.Save(w.Project(e, w.Git), "save"); !lock.IsBusy(err) {
		t.Errorf("Save = %v, want a busy store", err)
	}
}

func TestStopAt(t *testing.T) {
	t.Parallel()
	w := template.New(t)
	w.Git.Write("a", "2")
	e := w.Engine()
	save := func() error {
		_, err := e.Save(w.Project(e, w.Git), "save")
		return err //nolint:wrapcheck // compared below
	}
	step, err := testkit.StopAt(e, 0, save)
	if step == "" || err != nil {
		t.Fatalf("StopAt = %q, %v, want the first step", step, err)
	}
	w.WantSaved(w.Git, map[string]string{"a": "1"})
	if step, err := testkit.StopAt(e, 1000, save); step != "" || err != nil {
		t.Errorf("StopAt = %q, %v, want the whole save", step, err)
	}
	w.WantSaved(w.Git, map[string]string{"a": "2"})
}

func TestReopen(t *testing.T) {
	t.Parallel()
	w := template.New(t)
	again := testkit.Reopen(t, filepath.Dir(w.Home), w.Git.Key, w.Plain.Key)
	again.WantSaved(again.Git, map[string]string{"a": "1"})
	again.WantSaved(again.Plain, map[string]string{"n/b": "1"})
}
