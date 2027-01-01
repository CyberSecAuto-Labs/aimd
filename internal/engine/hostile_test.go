package engine_test

import (
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"

	"github.com/CyberSecAuto-Labs/aimd/internal/capture"
	"github.com/CyberSecAuto-Labs/aimd/internal/engine"
	"github.com/CyberSecAuto-Labs/aimd/internal/hide"
	"github.com/CyberSecAuto-Labs/aimd/internal/history"
	"github.com/CyberSecAuto-Labs/aimd/internal/testkit"
)

func onlyMac(t *testing.T) {
	t.Helper()
	if runtime.GOOS != "darwin" {
		t.Skip("only macOS takes different spellings for one name")
	}
}

func rename(t *testing.T, from, to string) {
	t.Helper()
	if err := os.Rename(from, to); err != nil {
		t.Fatal(err)
	}
}

func link(t *testing.T, to, at string) {
	t.Helper()
	if err := os.Symlink(to, at); err != nil {
		t.Fatal(err)
	}
}

func headOf(t *testing.T, w *testkit.World) string {
	t.Helper()
	return strings.TrimSpace(testkit.Git(t, w.StoreDir(), "rev-parse", "main"))
}

// during returns an engine that runs f once, at the given step.
func during(w *testkit.World, step string, f func()) *engine.Engine {
	e := w.Engine()
	e.Step = func(name string) error {
		if name == step && f != nil {
			f()
			f = nil
		}
		return nil
	}
	return e
}

// Linked worktrees share one exclude file, so the second one would replace the rules
// of the first.
func TestSecondWorktree(t *testing.T) {
	t.Parallel()
	for _, remote := range []bool{true, false} {
		w := testkit.NewWorld(t)
		if !remote {
			testkit.Git(t, w.Git.Root, "remote", "remove", "origin")
			w.Git.Key = ""
		}
		testkit.Git(t, w.Git.Root, "commit", "-q", "--allow-empty", "-m", "x")
		second := filepath.Join(filepath.Dir(w.Git.Root), "second")
		testkit.Git(t, w.Git.Root, "worktree", "add", "-q", second)
		w.Git.Write("private", "1")
		w.Track(w.Git, "private")
		other := &testkit.Folder{T: t, Root: second}
		other.Write("other", "1")
		if _, err := w.Engine().Track([]string{filepath.Join(second, "other")}); !errors.Is(err, engine.ErrSecondCopy) {
			t.Errorf("with a remote: %v; Track = %v, want ErrSecondCopy", remote, err)
		}
		if got := testkit.WouldAdd(t, w.Git.Root); len(got) != 0 {
			t.Errorf("git add -A stages %q", got)
		}
	}
}

func TestUntrackALinkToTheProject(t *testing.T) {
	t.Parallel()
	w := tracked(t)
	w.Git.Remove("AGENTS.md")
	link(t, ".", filepath.Join(w.Git.Root, "AGENTS.md"))
	if err := untrack("AGENTS.md")(w, w.Engine()); err != nil {
		t.Fatal(err)
	}
	wantTracked(t, w, w.Git, "notes")
	w.WantSaved(w.Git, files{"notes/a": "a 1", "notes/b": "b 1"})
	// From outside, the link is not the project either.
	outside := filepath.Join(t.TempDir(), "link")
	link(t, w.Git.Root, outside)
	if _, err := w.Engine().Untrack(outside); err == nil {
		t.Error("untracked everything through a link")
	}
	wantTracked(t, w, w.Git, "notes")
}

func TestFoldersUnderAnotherSpelling(t *testing.T) {
	onlyMac(t)
	w := tracked(t)
	base := filepath.Dir(w.Home)
	t.Chdir(filepath.Join(base, "AIMD"))
	if _, err := w.Engine().Track([]string{"record.json"}); !errors.Is(err, engine.ErrRefusedPlace) {
		t.Errorf("Track in aimd's own folder = %v, want ErrRefusedPlace", err)
	}
	for f, other := range map[*testkit.Folder]string{w.Git: "APP", w.Plain: "Plain"} {
		p, rel, err := w.Engine().ProjectFor(filepath.Join(base, other, "x"))
		if err != nil || p.Key != f.Key || p.Root != f.Root || rel != "x" {
			t.Errorf("ProjectFor(%s) = %+v, %q, %v", other, p, rel, err)
		}
	}
}

func TestRenamedInCaseOnly(t *testing.T) {
	t.Parallel()
	onlyMac(t)
	w := testkit.NewWorld(t)
	w.Git.Write("Été.md", "1")
	w.Track(w.Git, "Été.md")
	rename(t, filepath.Join(w.Git.Root, "Été.md"), filepath.Join(w.Git.Root, "été.md"))
	w.Git.Write("été.md", "2")
	r := w.Save(w.Git)
	if got := testkit.WouldAdd(t, w.Git.Root); len(got) != 0 || len(r.Visible) != 0 {
		t.Errorf("git add -A stages %q, reported %q", got, r.Visible)
	}
}

// A command works on the project it was given, or not at all.
func TestSaveNeverSwitchesProject(t *testing.T) {
	t.Parallel()
	t.Run("nested checkout moved away", func(t *testing.T) {
		t.Parallel()
		w := tracked(t)
		inner := &testkit.Folder{T: t, Root: filepath.Join(w.Git.Root, "inner")}
		inner.Write("x", "1")
		testkit.Git(t, inner.Root, "init", "-q")
		testkit.Git(t, inner.Root, "remote", "add", "origin", "https://example.com/me/inner.git")
		inner.Key = "example.com~me~inner"
		w.Track(inner, "x")
		e := w.Engine()
		p := w.Project(e, inner)
		rename(t, inner.Root, filepath.Join(t.TempDir(), "away"))
		w.Git.Write("AGENTS.md", "agents 2")
		if _, err := e.Save(p, "save"); !errors.Is(err, engine.ErrMoved) {
			t.Errorf("Save = %v, want ErrMoved", err)
		}
		w.WantSaved(w.Git, files{"AGENTS.md": "agents 1", "notes/a": "a 1", "notes/b": "b 1"})
	})
	t.Run("replaced by a link", func(t *testing.T) {
		t.Parallel()
		w := tracked(t)
		e := w.Engine()
		p := w.Project(e, w.Plain)
		rename(t, w.Plain.Root, w.Plain.Root+"-away")
		link(t, w.Git.Root, w.Plain.Root)
		w.Git.Write("AGENTS.md", "agents 2")
		if _, err := e.Save(p, "save"); !errors.Is(err, engine.ErrMoved) {
			t.Errorf("Save = %v, want ErrMoved", err)
		}
		w.WantSaved(w.Git, files{"AGENTS.md": "agents 1", "notes/a": "a 1", "notes/b": "b 1"})
	})
}

// A project keeps the first remote it had, even if it was tracked before that.
func TestFirstRemoteIsTheProject(t *testing.T) {
	t.Parallel()
	setup := func(t *testing.T) *testkit.World {
		w := testkit.NewWorld(t)
		testkit.Git(t, w.Git.Root, "remote", "remove", "origin")
		w.Git.Key = ""
		w.Git.Write("a", "1")
		w.Track(w.Git, "a")
		testkit.Git(t, w.Git.Root, "remote", "add", "origin", "https://example.com/me/app.git")
		w.Save(w.Git)
		return w
	}
	t.Run("another remote", func(t *testing.T) {
		t.Parallel()
		w := setup(t)
		testkit.Git(t, w.Git.Root, "remote", "set-url", "origin", "git@example.com:me/app.git")
		w.Save(w.Git) // the same one, written in another way
		testkit.Git(t, w.Git.Root, "remote", "set-url", "origin", "https://example.com/me/other.git")
		w.Git.Write("a", "2")
		if err := save(w, w.Engine()); !errors.Is(err, engine.ErrMoved) {
			t.Errorf("Save = %v, want ErrMoved", err)
		}
		w.WantSaved(w.Git, files{"a": "1"})
	})
	t.Run("second copy", func(t *testing.T) {
		t.Parallel()
		w := setup(t)
		second := &testkit.Folder{T: t, Root: filepath.Join(t.TempDir(), "second")}
		second.Write("a", "1")
		testkit.Git(t, second.Root, "init", "-q")
		testkit.Git(t, second.Root, "remote", "add", "origin", "https://example.com/me/app.git")
		if _, err := w.Engine().Track([]string{filepath.Join(second.Root, "a")}); !errors.Is(err, engine.ErrSecondCopy) {
			t.Errorf("Track = %v, want ErrSecondCopy", err)
		}
	})
}

func TestMovedPlainProject(t *testing.T) {
	w := tracked(t)
	rename(t, w.Plain.Root, w.Plain.Root+"-moved")
	t.Chdir(filepath.Join(w.Plain.Root+"-moved", "todo"))
	for _, path := range []string{"../todo", "x"} {
		if _, err := w.Engine().Track([]string{path}); !errors.Is(err, engine.ErrMoved) {
			t.Errorf("Track(%s) = %v, want ErrMoved", path, err)
		}
	}
}

func TestRulesChangeDuringTheSave(t *testing.T) {
	t.Parallel()
	t.Run("track", func(t *testing.T) {
		t.Parallel()
		w := tracked(t)
		if err := os.Mkdir(filepath.Join(w.Git.Root, "more"), 0o755); err != nil {
			t.Fatal(err)
		}
		before, head := w.Git.Read(".git/info/exclude"), headOf(t, w)
		e := during(w, "hidden", func() {
			w.Git.Write("more/x", "1")
			w.Git.Write(".gitignore", "!/more\n!/.ignore\n")
		})
		_, err := e.Track([]string{filepath.Join(w.Git.Root, "more")})
		var visible *hide.VisibleError
		if !errors.As(err, &visible) || !slices.Contains(visible.Paths, "more") {
			t.Errorf("Track = %v, want a VisibleError", err)
		}
		if headOf(t, w) != head || w.Git.Read(".git/info/exclude") != before {
			t.Errorf("something changed; exclude = %q", w.Git.Read(".git/info/exclude"))
		}
	})
	t.Run("save", func(t *testing.T) {
		t.Parallel()
		w := tracked(t)
		w.Git.Write("AGENTS.md", "agents 2")
		e := during(w, "hidden", func() { w.Git.Write(".gitignore", "!/AGENTS.md\n!/.ignore\n") })
		r, err := e.Save(w.Project(e, w.Git), "save")
		if err != nil || !slices.Equal(r.Visible, []string{"AGENTS.md"}) || len(r.Warnings) != 1 {
			t.Errorf("Save = %+v, %v", r, err)
		}
		if got := testkit.WouldAdd(t, w.Git.Root); !slices.Equal(got, []string{".gitignore", "AGENTS.md", "src/main.go"}) {
			t.Errorf("git add -A stages %q", got)
		}
	})
	t.Run("became a repository", func(t *testing.T) {
		t.Parallel()
		w := tracked(t)
		w.Plain.Write("todo/x", "x 2")
		e := during(w, "hidden", func() { testkit.Git(t, w.Plain.Root, "init", "-q") })
		if _, err := e.Save(w.Project(e, w.Plain), "save"); !errors.Is(err, engine.ErrMoved) {
			t.Errorf("Save = %v, want ErrMoved", err)
		}
	})
}

func TestStoreChangesDuringTheSave(t *testing.T) {
	t.Parallel()
	for _, step := range []string{"commit", "push"} {
		w := tracked(t)
		w.Git.Write("AGENTS.md", "agents 2")
		pushed := testkit.Git(t, w.Remote, "rev-parse", "main")
		var other string
		e := during(w, step, func() {
			testkit.Git(t, w.StoreDir(), "commit", "-q", "--allow-empty", "-m", "by hand")
			other = headOf(t, w)
		})
		r, err := e.Save(w.Project(e, w.Git), "save")
		if !errors.Is(err, history.ErrStoreChanged) || r.Push != history.NotPushed || r.Made != (step == "push") {
			t.Errorf("%s: Save = %+v, %v", step, r, err)
		}
		if headOf(t, w) != other || testkit.Git(t, w.Remote, "rev-parse", "main") != pushed {
			t.Errorf("%s: a branch moved", step)
		}
	}
}

func TestUntrackSavesNothingElse(t *testing.T) {
	t.Parallel()
	w := tracked(t)
	w.Ask = yes{}
	w.Git.Remove("AGENTS.md")
	w.Git.Write("notes/a", "a 2")
	head := headOf(t, w)
	if err := untrack("missing")(w, w.Engine()); !errors.Is(err, engine.ErrNotTracked) {
		t.Errorf("Untrack = %v, want ErrNotTracked", err)
	}
	if headOf(t, w) != head {
		t.Error("something was saved")
	}
}

func TestTrackedFolderBecameALink(t *testing.T) {
	t.Parallel()
	w := tracked(t)
	w.Git.Remove("notes")
	link(t, "src", filepath.Join(w.Git.Root, "notes"))
	w.Git.Write("AGENTS.md", "agents 2")
	r := w.Save(w.Git)
	if r.Result.Skipped["notes"] != capture.Link || len(r.Result.Deleted) != 0 {
		t.Errorf("report = %+v", r)
	}
	w.WantSaved(w.Git, files{"AGENTS.md": "agents 2", "notes/a": "a 1", "notes/b": "b 1"})
}
