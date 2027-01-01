package engine_test

import (
	"errors"
	"maps"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/CyberSecAuto-Labs/aimd/internal/capture"
	"github.com/CyberSecAuto-Labs/aimd/internal/engine"
	"github.com/CyberSecAuto-Labs/aimd/internal/history"
	"github.com/CyberSecAuto-Labs/aimd/internal/testkit"
)

func TestMain(m *testing.M) { testkit.Main(m) }

type files = map[string]string

// yes accepts every question.
type yes struct{}

func (yes) Secret(string) (save, answered bool)        { return true, true }
func (yes) Deletions([]string) (record, answered bool) { return true, true }
func (yes) Moved(engine.Move) (follow, answered bool)  { return true, true }

// tracked returns a world in which both projects have saved files.
func tracked(t *testing.T) *testkit.World {
	t.Helper()
	return trackedWorld.New(t)
}

// trackedFiles is what tracked saved of the Git project.
var trackedFiles = files{"AGENTS.md": "agents 1", "notes/a": "a 1", "notes/b": "b 1"}

var trackedWorld = testkit.Template{Build: func(w *testkit.World) {
	w.Git.Write("AGENTS.md", "agents 1")
	w.Git.Write("notes/a", "a 1")
	w.Git.Write("notes/b", "b 1")
	w.Git.Write("src/main.go", "package main")
	w.Plain.Write("todo/x", "x 1")
	w.Track(w.Git, "AGENTS.md", "notes")
	w.Track(w.Plain, "todo")
}}

func save(w *testkit.World, e *engine.Engine) error {
	p, _, err := e.ProjectFor(w.Git.Root)
	if err != nil {
		return err //nolint:wrapcheck // compared by tests
	}
	_, err = e.Save(p, "save")
	return err //nolint:wrapcheck // compared by tests
}

func TestTrackThenSave(t *testing.T) {
	t.Parallel()
	w := testkit.NewWorld(t)
	w.Git.Write("AGENTS.md", "1")
	w.Git.Write("notes/a", "1")
	w.Git.Write("src/x", "1")
	r := w.Track(w.Git, "AGENTS.md", "notes")
	if r.Push != history.Pushed || !r.Made || !slices.Equal(r.Result.New, []string{"AGENTS.md", "notes/a"}) {
		t.Errorf("report = %+v", r)
	}
	w.WantSaved(w.Git, files{"AGENTS.md": "1", "notes/a": "1"})
	if got := testkit.WouldAdd(t, w.Git.Root); !slices.Equal(got, []string{"src/x"}) {
		t.Errorf("git add -A stages %q", got)
	}
	if got := testkit.Search(t, w.Git.Root, "1"); !slices.Equal(got, []string{"AGENTS.md", "notes/a", "src/x"}) {
		t.Errorf("search finds %q", got)
	}

	w.Git.Write("notes/a", "2")
	w.Git.Write("notes/new", "1")
	w.Git.Remove("AGENTS.md")
	r = w.Save(w.Git)
	if !r.Made || len(r.Result.New) != 1 || len(r.Result.Changed) != 1 || len(r.Result.Deleted) != 1 {
		t.Errorf("report = %+v", r)
	}
	want := files{"notes/a": "2", "notes/new": "1"}
	w.WantSaved(w.Git, want)
	if got := testkit.BranchFiles(t, w.Remote, w.Git.Key); len(got) != len(want) {
		t.Errorf("the remote has %q", got)
	}
	if b, err := os.ReadFile(filepath.Join(w.StoreDir(), "projects", w.Git.Key, "files/notes/a")); err != nil || string(b) != "2" {
		t.Errorf("readable copy = %q, %v", b, err)
	}
	if r = w.Save(w.Git); r.Made || r.Push != history.NothingToPush {
		t.Errorf("nothing changed, but report = %+v", r)
	}
}

func TestSaveCrashEverywhere(t *testing.T) {
	want := files{"AGENTS.md": "agents 2", "notes/a": "a 1", "notes/new": "new"}
	testkit.Crash{
		Setup: func(t *testing.T) *testkit.World {
			w := tracked(t)
			w.Git.Write("AGENTS.md", "agents 2")
			w.Git.Write("notes/new", "new")
			w.Git.Remove("notes/b")
			w.Plain.Write("todo/x", "x 2")
			return w
		},
		Op: save,
		Stopped: func(t *testing.T, w *testkit.World, _ string) {
			if got := w.Saved(w.Git); !maps.Equal(got, want) && !maps.Equal(got, trackedFiles) {
				t.Errorf("half a save: %q", got)
			}
			w.WantSaved(w.Plain, files{"todo/x": "x 1"})
		},
		Between: func(w *testkit.World) {
			before := w.Saved(w.Git)
			w.Save(w.Plain)
			w.WantSaved(w.Git, before)
			w.WantSaved(w.Plain, files{"todo/x": "x 2"})
		},
		Check: func(t *testing.T, w *testkit.World, step string) {
			w.WantSaved(w.Git, want)
			if step != "none" {
				w.WantSaved(w.Plain, files{"todo/x": "x 2"})
			}
			if n := strings.Count(testkit.Git(t, w.StoreDir(), "log", "--format=%s", "main"), "save: app"); n != 1 {
				t.Errorf("saved %d times, want once", n)
			}
			if got, onRemote := testkit.Git(t, w.StoreDir(), "rev-parse", "main"), testkit.Git(t, w.Remote, "rev-parse", "main"); got != onRemote {
				t.Error("the remote is behind")
			}
		},
	}.AtEveryStep(t)
}

func TestTrackCrashEverywhere(t *testing.T) {
	testkit.Crash{
		Setup: func(t *testing.T) *testkit.World {
			w := tracked(t)
			w.Git.Write("more/x", "1")
			return w
		},
		Op: func(w *testkit.World, e *engine.Engine) error {
			_, err := e.Track([]string{filepath.Join(w.Git.Root, "more")})
			return err //nolint:wrapcheck // compared by tests
		},
		Between: func(w *testkit.World) { w.Save(w.Plain) },
		Stopped: func(t *testing.T, w *testkit.World, _ string) {
			_, saved := w.Saved(w.Git)["more/x"]
			if visible := slices.Contains(testkit.WouldAdd(t, w.Git.Root), "more/x"); saved && visible {
				t.Error("saved before it was hidden")
			}
		},
		Check: func(t *testing.T, w *testkit.World, _ string) {
			w.WantSaved(w.Git, files{"AGENTS.md": "agents 1", "notes/a": "a 1", "notes/b": "b 1", "more/x": "1"})
			if got := testkit.WouldAdd(t, w.Git.Root); !slices.Equal(got, []string{"src/main.go"}) {
				t.Errorf("git add -A stages %q", got)
			}
		},
	}.AtEveryStep(t)
}

// projectChanges are the differences aimd made besides its own two blocks and the
// hidden folder in which the old versions of those files stay for a day.
func projectChanges(before, after map[string]string) []string {
	return slices.DeleteFunc(testkit.Diff(withoutBlocks(before), withoutBlocks(after)), func(d string) bool {
		return strings.HasPrefix(d, ".git/aimd") || strings.HasPrefix(d, ".aimd-restore")
	})
}

var block = regexp.MustCompile(`(?s)\n*# >>> aimd.*# <<< aimd files\n`)

func withoutBlocks(snapshot map[string]string) map[string]string {
	out := maps.Clone(snapshot)
	for _, name := range []string{".git/info/exclude", ".ignore"} {
		if s, ok := out[name]; ok {
			s = strings.TrimRight(block.ReplaceAllString(s, ""), "\n")
			if out[name] = s; name == ".ignore" && !strings.Contains(s, "\n") && strings.HasSuffix(s, " ") {
				delete(out, name) // aimd made it, with nothing else in it
			}
		}
	}
	return out
}

func TestSaveNeverTouchesProject(t *testing.T) {
	t.Parallel()
	w := tracked(t)
	for _, f := range []*testkit.Folder{w.Git, w.Plain} {
		f.Write("odd/run.sh", "#!/bin/sh")
		if err := os.Chmod(filepath.Join(f.Root, "odd/run.sh"), 0o754); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink("run.sh", filepath.Join(f.Root, "odd/link")); err != nil {
			t.Fatal(err)
		}
		f.Write("odd/.env", "SECRET=1")
		if err := os.Mkdir(filepath.Join(f.Root, "odd/empty"), 0o711); err != nil {
			t.Fatal(err)
		}
		if f == w.Git {
			f.Write(".git/info/exclude", f.Read(".git/info/exclude")+"/mine\n")
			if err := os.Chmod(filepath.Join(f.Root, ".git/info/exclude"), 0o640); err != nil {
				t.Fatal(err)
			}
		}
		before := f.Snapshot()
		w.Track(f, "odd")
		f.Remove("odd/link")
		delete(before, "odd/link")
		w.Save(f)
		w.Save(f)
		if d := projectChanges(before, f.Snapshot()); len(d) != 0 {
			t.Errorf("changed in the project:\n%s", strings.Join(d, "\n"))
		}
	}
}

func TestHeldSecretStaysOutOfSearch(t *testing.T) {
	t.Parallel()
	w := tracked(t)
	w.Git.Write("notes/.env", "TOKEN")
	r := w.Save(w.Git)
	if r.Result.Held["notes/.env"] != capture.LikelySecret {
		t.Errorf("held = %v", r.Result.Held)
	}
	if got := testkit.Search(t, w.Git.Root, "TOKEN"); len(got) != 0 {
		t.Errorf("search finds %q", got)
	}
	w.Ask = yes{}
	w.Save(w.Git)
	if got := testkit.Search(t, w.Git.Root, "TOKEN"); len(got) != 1 {
		t.Errorf("after saving it, search finds %q", got)
	}
	// The answer is remembered by a new process that cannot ask.
	w.Ask = nil
	w.Git.Write("notes/.env", "TOKEN 2")
	w.Save(w.Git)
	if got := w.Saved(w.Git)["notes/.env"]; got != "TOKEN 2" {
		t.Errorf("saved = %q", got)
	}
}

func TestSaveReportsVisibleFiles(t *testing.T) {
	t.Parallel()
	w := tracked(t)
	w.Git.Write(".gitignore", "!/AGENTS.md\n")
	w.Git.Write("AGENTS.md", "agents 2")
	// Somebody also cleaned the exclude file.
	w.Git.Write(".git/info/exclude", "")
	r := w.Save(w.Git)
	if !slices.Equal(r.Visible, []string{"AGENTS.md"}) {
		t.Errorf("visible = %q", r.Visible)
	}
	if got := testkit.WouldAdd(t, w.Git.Root); !slices.Equal(got, []string{".gitignore", "AGENTS.md", "src/main.go"}) {
		t.Errorf("notes must be hidden again; git add -A stages %q", got)
	}
	if w.Saved(w.Git)["AGENTS.md"] != "agents 2" {
		t.Error("a visible file must still be saved")
	}
}

func TestSaveReportsFilesInProjectGit(t *testing.T) {
	t.Parallel()
	w := tracked(t)
	w.Git.Write("notes/api.md", "x")
	testkit.Git(t, w.Git.Root, "add", "-f", "notes/api.md")
	index := testkit.Git(t, w.Git.Root, "ls-files", "-s")
	r := w.Save(w.Git)
	if !slices.Equal(r.InGit, []string{"notes/api.md"}) {
		t.Errorf("InGit = %q", r.InGit)
	}
	if testkit.Git(t, w.Git.Root, "ls-files", "-s") != index {
		t.Error("the project's index changed")
	}
}

func TestSaveOfflineThenPushes(t *testing.T) {
	t.Parallel()
	w := tracked(t)
	if err := os.Rename(w.Remote, w.Remote+".away"); err != nil {
		t.Fatal(err)
	}
	w.Git.Write("AGENTS.md", "agents 2")
	r := w.Save(w.Git)
	if !r.Made || r.Push != history.Offline || r.PushProblem == "" {
		t.Errorf("report = %+v", r)
	}
	if err := os.Rename(w.Remote+".away", w.Remote); err != nil {
		t.Fatal(err)
	}
	r = w.Save(w.Git)
	if r.Made || r.Push != history.Pushed {
		t.Errorf("report = %+v", r)
	}
	if got := testkit.BranchFiles(t, w.Remote, w.Git.Key)["AGENTS.md"]; got != "agents 2" {
		t.Errorf("the remote has %q", got)
	}
}

// leaves presses Ctrl-C at every question.
type leaves struct{ asked []string }

func (l *leaves) Secret(p string) (save, answered bool) {
	l.asked = append(l.asked, p)
	return true, false
}
func (*leaves) Deletions([]string) (record, answered bool) { return true, false }
func (*leaves) Moved(engine.Move) (follow, answered bool)  { return true, false }

func TestInterruptedQuestion(t *testing.T) {
	t.Parallel()
	w := tracked(t)
	w.Git.Write("notes/.env", "TOKEN")
	w.Git.Write("notes/a", "a 2")
	ask := &leaves{}
	w.Ask = ask
	r := w.Save(w.Git)
	if len(r.Result.Held) != 1 || !slices.Equal(ask.asked, []string{"notes/.env"}) {
		t.Errorf("held = %v, asked about %q", r.Result.Held, ask.asked)
	}
	w.WantSaved(w.Git, files{"AGENTS.md": "agents 1", "notes/a": "a 2", "notes/b": "b 1"})
	for name, content := range w.Git.Snapshot() {
		if strings.HasPrefix(name, ".git/aimd/") && (!strings.HasPrefix(name, ".git/aimd/shared-") || strings.Contains(content, "TOKEN")) {
			t.Errorf("left behind: %s: %s", name, content)
		}
	}
	w.Save(w.Git) // the lock is free
	if objects := testkit.Git(t, w.StoreDir(), "cat-file", "--batch-all-objects", "--batch"); strings.Contains(objects, "TOKEN") {
		t.Error("the unanswered secret is in the store")
	}
}

func TestSaveNeedsATrackedProject(t *testing.T) {
	t.Parallel()
	w := testkit.NewWorld(t)
	e := w.Engine()
	if _, err := e.Save(w.Project(e, w.Git), "save"); !errors.Is(err, engine.ErrNotTracked) {
		t.Errorf("err = %v, want ErrNotTracked", err)
	}
}

func TestSaveKeepsToTheStoreLock(t *testing.T) {
	t.Parallel()
	w := tracked(t)
	testkit.HoldLock(t, w.StoreDir())
	e := w.Engine()
	e.LockWait = 1
	if err := save(w, e); err == nil {
		t.Error("saved although another aimd holds the store")
	}
}

func TestUnfinishedGitStopsSave(t *testing.T) {
	t.Parallel()
	w := tracked(t)
	e := w.Engine()
	if err := os.WriteFile(filepath.Join(w.StoreDir(), ".git/MERGE_HEAD"), []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := save(w, e); !errors.Is(err, history.ErrUnfinishedGit) {
		t.Errorf("err = %v", err)
	}
}
