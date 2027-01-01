package engine_test

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"

	"github.com/CyberSecAuto-Labs/aimd/internal/engine"
	"github.com/CyberSecAuto-Labs/aimd/internal/hide"
	"github.com/CyberSecAuto-Labs/aimd/internal/history"
	"github.com/CyberSecAuto-Labs/aimd/internal/testkit"
)

func trackedPaths(t *testing.T, w *testkit.World, f *testkit.Folder) (tracked, except []string) {
	t.Helper()
	e := w.Engine()
	head, err := e.Store.Head()
	if err != nil {
		t.Fatal(err)
	}
	info, _, err := e.Store.Load(head, f.Key)
	if errors.Is(err, history.ErrNothingSaved) {
		return nil, nil
	}
	if err != nil {
		t.Fatal(err)
	}
	for _, p := range info.Tracked {
		tracked = append(tracked, p.Path)
	}
	return tracked, info.Except
}

func wantTracked(t *testing.T, w *testkit.World, f *testkit.Folder, want ...string) {
	t.Helper()
	if got, _ := trackedPaths(t, w, f); !slices.Equal(got, want) {
		t.Errorf("tracked = %q, want %q", got, want)
	}
}

func TestTrackFromSubfolder(t *testing.T) {
	w := testkit.NewWorld(t)
	w.Git.Write("notes/a", "1")
	w.Git.Write("src/x", "1")
	t.Chdir(filepath.Join(w.Git.Root, "src"))
	if _, err := w.Engine().Track([]string{"../notes"}); err != nil {
		t.Fatal(err)
	}
	wantTracked(t, w, w.Git, "notes")
}

func TestTrackThroughSymlinkedFolder(t *testing.T) {
	t.Parallel()
	w := testkit.NewWorld(t)
	w.Git.Write("notes/a", "1")
	link := filepath.Join(t.TempDir(), "shortcut")
	if err := os.Symlink(w.Git.Root, link); err != nil {
		t.Fatal(err)
	}
	if _, err := w.Engine().Track([]string{filepath.Join(link, "notes")}); err != nil {
		t.Fatal(err)
	}
	wantTracked(t, w, w.Git, "notes")
}

func TestTrackUsesTheSpellingOnDisk(t *testing.T) {
	t.Parallel()
	if runtime.GOOS != "darwin" {
		t.Skip("only macOS finds a file under another spelling")
	}
	w := testkit.NewWorld(t)
	w.Git.Write("Notes/cafe\u0301", "1")
	w.Track(w.Git, "NOTES/caf\u00e9")
	wantTracked(t, w, w.Git, "Notes/cafe\u0301")
	if got := testkit.WouldAdd(t, w.Git.Root); len(got) != 0 {
		t.Errorf("git add -A stages %q", got)
	}
	if got := testkit.Search(t, w.Git.Root, "1"); len(got) != 1 {
		t.Errorf("search finds %q", got)
	}
}

func TestTrackStopsWhenVisible(t *testing.T) {
	t.Parallel()
	w := tracked(t)
	w.Git.Write("secret.md", "1")
	w.Git.Write(".gitignore", "!secret.md\n")
	before, head := w.Git.Snapshot(), testkit.Git(t, w.StoreDir(), "rev-parse", "main")
	_, err := w.Engine().Track([]string{filepath.Join(w.Git.Root, "secret.md")})
	var visible *hide.VisibleError
	if !errors.As(err, &visible) {
		t.Errorf("Track = %v, want a VisibleError", err)
	}
	after := w.Git.Snapshot()
	if before[".git/info/exclude"] != after[".git/info/exclude"] || before[".ignore"] != after[".ignore"] {
		t.Errorf("exclude = %q, .ignore = %q", after[".git/info/exclude"], after[".ignore"])
	}
	if d := projectChanges(before, after); len(d) != 0 {
		t.Errorf("changed:\n%s", strings.Join(d, "\n"))
	}
	if testkit.Git(t, w.StoreDir(), "rev-parse", "main") != head {
		t.Error("something was saved")
	}
	wantTracked(t, w, w.Git, "AGENTS.md", "notes")
}

func TestTrackRefuses(t *testing.T) {
	w := testkit.NewWorld(t)
	for _, f := range []string{".ignore", ".rgignore", ".aimd-restore/x", ".gitignore", "sub/.gitignore", "notes/.gitignore", "notes/a", "br\neak"} {
		w.Git.Write(f, "1")
	}
	if err := os.Symlink("notes", filepath.Join(w.Git.Root, "link")); err != nil {
		t.Fatal(err)
	}
	for _, p := range []string{
		".ignore", ".rgignore", ".aimd-restore", ".aimd-restore/x", ".gitignore", "sub/.gitignore", ".git", ".git/config", ".", "missing", "link", "br\neak",
	} {
		if _, err := w.Engine().Track([]string{filepath.Join(w.Git.Root, p)}); err == nil {
			t.Errorf("Track(%q) succeeded", p)
		}
	}
	w.Track(w.Git, "notes")
	if _, ok := w.Saved(w.Git)["notes/.gitignore"]; !ok {
		t.Error("a .gitignore inside a tracked folder is not saved")
	}
	if _, err := w.Engine().Track([]string{filepath.Join(w.Git.Root, "notes/.gitignore")}); err != nil {
		t.Errorf("already covered: %v", err)
	}

	// Places that must never become a project.
	home := t.TempDir()
	t.Setenv("HOME", home)
	if err := os.WriteFile(filepath.Join(home, "x"), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	outer := filepath.Dir(w.Home)
	inStore := filepath.Join(w.StoreDir(), "projects")
	for dir, path := range map[string]string{home: "x", "/": "etc", outer: "plain", w.Home: "store", inStore: w.Git.Key} {
		t.Chdir(dir)
		if _, err := w.Engine().Track([]string{path}); !errors.Is(err, engine.ErrRefusedPlace) {
			t.Errorf("Track in %s = %v, want ErrRefusedPlace", dir, err)
		}
	}
	testkit.Git(t, outer, "init", "-q")
	if _, err := w.Engine().Track([]string{filepath.Join(outer, "plain")}); !errors.Is(err, engine.ErrRefusedPlace) {
		t.Errorf("a repository around the store: %v", err)
	}
}

func TestTrackOverlap(t *testing.T) {
	t.Parallel()
	w := testkit.NewWorld(t)
	w.Git.Write("notes/a", "1")
	w.Git.Write("notes/b", "1")
	w.Track(w.Git, "notes/a")
	w.Track(w.Git, "notes")
	wantTracked(t, w, w.Git, "notes")
	head := testkit.Git(t, w.StoreDir(), "rev-parse", "main")
	w.Track(w.Git, "notes/b")
	wantTracked(t, w, w.Git, "notes")
	if testkit.Git(t, w.StoreDir(), "rev-parse", "main") != head {
		t.Error("tracking something already covered made a save")
	}
}

func TestTrackSeveralProjectsIsRefused(t *testing.T) {
	t.Parallel()
	w := tracked(t)
	w.Git.Write("x", "1")
	w.Plain.Write("x", "1")
	if _, err := w.Engine().Track([]string{filepath.Join(w.Git.Root, "x"), filepath.Join(w.Plain.Root, "x")}); err == nil {
		t.Error("Track took paths of two projects")
	}
}

func TestProjectForNestedCheckout(t *testing.T) {
	w := tracked(t)
	inner := filepath.Join(w.Git.Root, "vendor/inner")
	w.Git.Write("vendor/inner/notes/x", "1")
	testkit.Git(t, inner, "init", "-q")
	w.Plain.Write("todo/repo/y", "1")
	testkit.Git(t, filepath.Join(w.Plain.Root, "todo/repo"), "init", "-q")
	t.Chdir(w.Git.Root)
	for path, want := range map[string][2]string{
		"vendor/inner/notes/x":                     {inner, "notes/x"},
		"vendor/inner/notes/absent":                {inner, "notes/absent"},
		"vendor/inner/no/such":                     {inner, "no/such"},
		"vendor/inner":                             {inner, ""},
		"notes/a":                                  {w.Git.Root, "notes/a"},
		filepath.Join(w.Plain.Root, "todo/repo/y"): {filepath.Join(w.Plain.Root, "todo/repo"), "y"},
		filepath.Join(w.Plain.Root, "todo/x"):      {w.Plain.Root, "todo/x"},
		filepath.Join(w.Plain.Root, "other/z"):     {w.Plain.Root, "other/z"},
	} {
		p, rel, err := w.Engine().ProjectFor(path)
		if err != nil || p.Root != want[0] || rel != want[1] {
			t.Errorf("ProjectFor(%s) = %s, %q, %v; want %q", path, p.Root, rel, err, want)
		}
	}
}

func TestMovedOrReplacedProject(t *testing.T) {
	t.Parallel()
	try := func(w *testkit.World, dir string) error {
		e := w.Engine()
		p, _, err := e.ProjectFor(dir)
		if err != nil {
			return err //nolint:wrapcheck // compared below
		}
		_, err = e.Save(p, "save")
		return err //nolint:wrapcheck // compared below
	}
	t.Run("moved", func(t *testing.T) {
		w := tracked(t)
		rename(t, w.Git.Root, w.Git.Root+"2")
		if err := try(w, w.Git.Root+"2"); !errors.Is(err, engine.ErrMoved) {
			t.Errorf("err = %v, want ErrMoved", err)
		}
	})
	t.Run("replaced", func(t *testing.T) {
		w := tracked(t)
		for _, f := range []*testkit.Folder{w.Git, w.Plain} {
			rename(t, f.Root, f.Root+"2")
			f.Write("notes/a", "another folder")
			if f == w.Git {
				testkit.Git(t, f.Root, "init", "-q")
				testkit.Git(t, f.Root, "remote", "add", "origin", "https://example.com/me/app.git")
			}
			if err := try(w, f.Root); !errors.Is(err, engine.ErrMoved) {
				t.Errorf("err = %v, want ErrMoved", err)
			}
		}
	})
	t.Run("became a repository", func(t *testing.T) {
		w := tracked(t)
		testkit.Git(t, w.Plain.Root, "init", "-q")
		if err := try(w, w.Plain.Root); !errors.Is(err, engine.ErrMoved) {
			t.Errorf("err = %v, want ErrMoved", err)
		}
	})
	t.Run("now inside a repository", func(t *testing.T) {
		w := tracked(t)
		testkit.Git(t, filepath.Dir(w.Plain.Root), "init", "-q")
		if err := try(w, w.Plain.Root); !errors.Is(err, engine.ErrMoved) {
			t.Errorf("err = %v, want ErrMoved", err)
		}
	})
	t.Run("no longer a repository", func(t *testing.T) {
		w := tracked(t)
		rename(t, filepath.Join(w.Git.Root, ".git"), filepath.Join(w.Git.Root, "git-away"))
		if err := try(w, w.Git.Root); !errors.Is(err, engine.ErrMoved) {
			t.Errorf("err = %v, want ErrMoved", err)
		}
	})
	t.Run("another remote", func(t *testing.T) {
		w := tracked(t)
		testkit.Git(t, w.Git.Root, "remote", "set-url", "origin", "https://example.com/me/other.git")
		if err := try(w, w.Git.Root); !errors.Is(err, engine.ErrMoved) {
			t.Errorf("err = %v, want ErrMoved", err)
		}
	})
	t.Run("second copy", func(t *testing.T) {
		w := tracked(t)
		second := filepath.Join(t.TempDir(), "again")
		if err := os.Mkdir(second, 0o755); err != nil {
			t.Fatal(err)
		}
		testkit.Git(t, second, "init", "-q")
		testkit.Git(t, second, "remote", "add", "origin", "git@example.com:me/app.git")
		if err := try(w, second); !errors.Is(err, engine.ErrSecondCopy) || !strings.Contains(err.Error(), w.Git.Root) {
			t.Errorf("err = %v, want ErrSecondCopy naming the first", err)
		}
	})
	t.Run("record lost", func(t *testing.T) {
		w := tracked(t)
		if err := os.Remove(filepath.Join(w.Home, "record.json")); err != nil {
			t.Fatal(err)
		}
		if err := try(w, w.Git.Root); !errors.Is(err, engine.ErrMoved) {
			t.Errorf("err = %v, want ErrMoved", err)
		}
	})
}

func TestRemoteAddedLater(t *testing.T) {
	t.Parallel()
	w := testkit.NewWorld(t)
	testkit.Git(t, w.Git.Root, "remote", "remove", "origin")
	w.Git.Write("a", "1")
	w.Git.Key = ""
	w.Track(w.Git, "a")
	testkit.Git(t, w.Git.Root, "remote", "add", "origin", "https://example.com/me/app.git")
	w.Git.Write("a", "2")
	w.Save(w.Git)
	w.WantSaved(w.Git, files{"a": "2"})
}

func untrack(path string) func(w *testkit.World, e *engine.Engine) error {
	return func(w *testkit.World, e *engine.Engine) error {
		_, err := e.Untrack(filepath.Join(w.Git.Root, path))
		return err //nolint:wrapcheck // compared by tests
	}
}

func TestUntrackOrder(t *testing.T) {
	testkit.Crash{
		Setup: tracked,
		Op: func(w *testkit.World, e *engine.Engine) error {
			err := untrack("notes")(w, e)
			if saved, _ := trackedPaths(t, w, w.Git); errors.Is(err, engine.ErrNotTracked) && !slices.Contains(saved, "notes") {
				return nil // the first try got that far, and the second did the rest
			}
			return err
		},
		Between: func(w *testkit.World) { w.Save(w.Plain) },
		Stopped: func(t *testing.T, w *testkit.World, step string) {
			saved, _ := trackedPaths(t, w, w.Git)
			visible, still := slices.Contains(testkit.WouldAdd(t, w.Git.Root), "notes/a"), slices.Contains(saved, "notes")
			if visible && still {
				t.Error("visible to git while still tracked")
			}
			if step == "committed" && (visible || still) {
				t.Errorf("right after the commit: visible = %v, tracked = %v", visible, still)
			}
		},
		Check: func(t *testing.T, w *testkit.World, _ string) {
			wantTracked(t, w, w.Git, "AGENTS.md")
			if got := testkit.WouldAdd(t, w.Git.Root); !slices.Equal(got, []string{"notes/a", "notes/b", "src/main.go"}) {
				t.Errorf("git add -A stages %q", got)
			}
			if w.Git.Read("notes/a") != "a 1" {
				t.Error("the file changed")
			}
			w.WantSaved(w.Git, files{"AGENTS.md": "agents 1"})
		},
	}.AtEveryStep(t)
}

func TestUntrackInsideFolder(t *testing.T) {
	t.Parallel()
	w := tracked(t)
	if err := untrack("notes/a")(w, w.Engine()); err != nil {
		t.Fatal(err)
	}
	if _, except := trackedPaths(t, w, w.Git); !slices.Equal(except, []string{"notes/a"}) {
		t.Errorf("except = %q", except)
	}
	if got := testkit.WouldAdd(t, w.Git.Root); !slices.Equal(got, []string{"src/main.go"}) {
		t.Errorf("git add -A stages %q", got)
	}
	// Its last saved version stays, and no new ones are added.
	w.WantSaved(w.Git, files{"AGENTS.md": "agents 1", "notes/a": "a 1", "notes/b": "b 1"})
	if v, err := w.Engine().Store.Log(w.Git.Key, "notes/a", 0); err != nil || len(v) != 1 {
		t.Errorf("Log = %+v, %v", v, err)
	}
	if got := testkit.Search(t, w.Git.Root, "a 1"); len(got) != 0 {
		t.Errorf("search finds %q", got)
	}
	w.Git.Write("notes/a", "a 2")
	if r := w.Save(w.Git); r.Made {
		t.Errorf("an untracked file was saved: %+v", r)
	}
	// Tracking it again brings it back, but not from below.
	w.Git.Write("notes/d/x", "1")
	w.Git.Write("notes/d/y", "1")
	w.Save(w.Git)
	if err := untrack("notes/d")(w, w.Engine()); err != nil {
		t.Fatal(err)
	}
	if _, err := w.Engine().Track([]string{filepath.Join(w.Git.Root, "notes/d/x")}); err == nil {
		t.Error("tracked a file inside a folder that was untracked")
	}
	w.Track(w.Git, "notes/a")
	w.WantSaved(w.Git, files{"AGENTS.md": "agents 1", "notes/a": "a 2", "notes/b": "b 1", "notes/d/x": "1", "notes/d/y": "1"})
	// The folder as a whole forgets its exceptions.
	if err := untrack("notes")(w, w.Engine()); err != nil {
		t.Fatal(err)
	}
	if got, except := trackedPaths(t, w, w.Git); !slices.Equal(got, []string{"AGENTS.md"}) || len(except) != 0 {
		t.Errorf("tracked = %q, except = %q", got, except)
	}
}

func TestUntrackEverythingBelow(t *testing.T) {
	t.Parallel()
	w := testkit.NewWorld(t)
	for _, f := range []string{".claude/commands/a", ".claude/agents/b", "c"} {
		w.Git.Write(f, "1")
	}
	w.Track(w.Git, ".claude/commands", ".claude/agents", "c")
	if err := untrack(".claude")(w, w.Engine()); err != nil {
		t.Fatal(err)
	}
	wantTracked(t, w, w.Git, "c")
	if err := untrack("nothing")(w, w.Engine()); !errors.Is(err, engine.ErrNotTracked) {
		t.Errorf("err = %v, want ErrNotTracked", err)
	}
	if err := untrack("c")(w, w.Engine()); err != nil {
		t.Fatal(err)
	}
	if got := w.Git.Read(".ignore"); got != "(missing)" {
		t.Errorf(".ignore = %q", got)
	}
	if got := w.Git.Read(".git/info/exclude"); strings.Contains(got, "aimd") {
		t.Errorf("exclude = %q", got)
	}
}

func TestUntrackKeepsHeldSecretsOutOfSearch(t *testing.T) {
	t.Parallel()
	w := tracked(t)
	w.Git.Write("notes/.env", "TOKEN")
	w.Save(w.Git)
	if err := untrack("AGENTS.md")(w, w.Engine()); err != nil {
		t.Fatal(err)
	}
	if got := testkit.Search(t, w.Git.Root, "TOKEN"); len(got) != 0 {
		t.Errorf("search finds %q", got)
	}
}

func TestRealAddNeverStagesPrivateFiles(t *testing.T) {
	t.Parallel()
	w := testkit.NewWorld(t)
	w.Git.Write("src/main.go", "x")
	w.Git.Write("last/keep", "1")
	w.Track(w.Git, "last")

	ctx, stop := context.WithCancel(context.Background())
	done := make(chan struct{})
	adds := 0
	go func() {
		defer close(done)
		for ctx.Err() == nil {
			// Not CommandContext: a killed git would leave its index lock behind.
			if out, err := exec.Command("git", "-C", w.Git.Root, "add", "-A").CombinedOutput(); err != nil {
				t.Errorf("git add: %v\n%s", err, out)
			}
			adds++
		}
	}()
	for i := range 6 {
		// Git does not see an empty folder, so everything in it appears after the
		// folder was hidden.
		dir := fmt.Sprintf("private%d", i)
		if err := os.Mkdir(filepath.Join(w.Git.Root, dir), 0o755); err != nil {
			t.Error(err)
		}
		w.Track(w.Git, dir)
		w.Git.Write(dir+"/a", "1")
		w.Save(w.Git)
		if err := untrack(dir+"/a")(w, w.Engine()); err != nil {
			t.Error(err)
		}
		w.Track(w.Git, dir+"/a")
	}
	// Without anything tracked, the search file goes, and it names the folders.
	for i := range 6 {
		dir := fmt.Sprintf("private%d", i)
		w.Git.Remove(dir)
		if err := untrack(dir)(w, w.Engine()); err != nil {
			t.Error(err)
		}
	}
	if err := untrack("last")(w, w.Engine()); err != nil {
		t.Error(err)
	}
	stop()
	<-done
	if adds < 10 {
		t.Errorf("git add ran only %d times", adds)
	}
	for _, f := range strings.Split(testkit.Git(t, w.Git.Root, "ls-files", "-z"), "\x00") {
		if strings.HasPrefix(f, "private") || f == ".ignore" {
			t.Errorf("staged: %s", f)
		}
	}
}
