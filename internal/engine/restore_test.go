package engine_test

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"
	"time"

	"golang.org/x/sys/unix"

	"github.com/CyberSecAuto-Labs/aimd/internal/capture"
	"github.com/CyberSecAuto-Labs/aimd/internal/engine"
	"github.com/CyberSecAuto-Labs/aimd/internal/hide"
	"github.com/CyberSecAuto-Labs/aimd/internal/history"
	"github.com/CyberSecAuto-Labs/aimd/internal/testkit"
)

func restoreIn(_ *testkit.World, e *engine.Engine, f *testkit.Folder, version string, paths ...string) (engine.RestoreReport, error) {
	p, _, err := e.ProjectFor(f.Root)
	if err != nil {
		return engine.RestoreReport{}, err //nolint:wrapcheck // compared by tests
	}
	return e.Restore(p, engine.RestoreRequest{Paths: paths, Version: version}) //nolint:wrapcheck // compared by tests
}

func restore(t *testing.T, w *testkit.World, version string, paths ...string) engine.RestoreReport {
	t.Helper()
	r, err := restoreIn(w, w.Engine(), w.Git, version, paths...)
	if err != nil {
		t.Fatalf("Restore(%q, %q): %v", paths, version, err)
	}
	return r
}

func tidy(t *testing.T, w *testkit.World) []string {
	t.Helper()
	e := w.Engine()
	left, err := e.Tidy(w.Project(e, w.Git))
	if err != nil {
		t.Fatalf("Tidy: %v", err)
	}
	var where []string
	for _, l := range left {
		where = append(where, l.Where)
	}
	return where
}

// copies returns what earlier restores displaced and aimd still keeps, by project path.
func copies(t *testing.T, w *testkit.World) map[string][]string {
	t.Helper()
	found := map[string][]string{}
	items, err := filepath.Glob(filepath.Join(w.Git.Root, ".git/aimd/restore-*/note.json"))
	if err != nil {
		t.Fatal(err)
	}
	for _, item := range items {
		var note struct{ Path string }
		b, err := os.ReadFile(item)
		if err == nil {
			err = json.Unmarshal(b, &note)
		}
		if err != nil {
			t.Fatal(err)
		}
		for _, name := range []string{"content", "content.going"} {
			if b, err := os.ReadFile(filepath.Join(filepath.Dir(item), name)); err == nil {
				found[note.Path] = append(found[note.Path], string(b))
			}
		}
	}
	return found
}

// wantNotLost checks that a content of a file can be found again: in the history of
// that very file, in the project, or in a kept copy whose note says it is from there.
func wantNotLost(t *testing.T, w *testkit.World, rel, content string) {
	t.Helper()
	if w.Git.Read(rel) != content && !slices.Contains(w.Contents(w.Git, rel), content) && !slices.Contains(copies(t, w)[rel], content) {
		t.Errorf("%s: %q is neither saved nor on disk", rel, content)
	}
}

// wantSettled tidies up once a day. Each content of a file must stay in
// the project, or be saved, or be in a file that is reported each time.
func wantSettled(t *testing.T, w *testkit.World, want map[string][]string) {
	t.Helper()
	for range 2 { // the first may only find out that a copy is there
		w.Now = w.Now.Add(25 * time.Hour)
		var reported []string
		for _, where := range tidy(t, w) {
			b, err := os.ReadFile(where)
			if err != nil {
				t.Errorf("a file that needs attention: %v", err)
			}
			reported = append(reported, string(b))
		}
		for rel, contents := range want {
			saved := w.Contents(w.Git, rel)
			for _, c := range contents {
				if w.Git.Read(rel) != c && !slices.Contains(saved, c) && !slices.Contains(reported, c) {
					t.Errorf("%s: %q is neither saved nor reported", rel, c)
				}
			}
		}
	}
	if left := copies(t, w); len(left) != 0 {
		t.Errorf("kept for days: %q", left)
	}
}

func wantFiles(t *testing.T, f *testkit.Folder, want files) {
	t.Helper()
	for rel, content := range want {
		if got := f.Read(rel); got != content {
			t.Errorf("%s = %q, want %q", rel, got, content)
		}
	}
}

func TestRestoreMissingOnly(t *testing.T) {
	t.Parallel()
	w := tracked(t)
	w.Git.Remove("notes/a", "AGENTS.md")
	w.Git.Write("notes/b", "edited")
	w.Git.Write("notes/new", "new")
	r := restore(t, w, "")
	wantFiles(t, w.Git, files{"notes/a": "a 1", "AGENTS.md": "agents 1", "notes/b": "edited", "notes/new": "new"})
	if !slices.Equal(r.Restored, []string{"AGENTS.md", "notes/a"}) || !slices.Equal(r.LeftAlone, []string{"notes/b"}) {
		t.Errorf("report = %+v", r)
	}
	if got := testkit.WouldAdd(t, w.Git.Root); !slices.Equal(got, []string{"src/main.go"}) {
		t.Errorf("git add -A stages %q", got)
	}
}

func TestRestoreCrashEverywhere(t *testing.T) {
	testkit.Crash{
		Setup: func(t *testing.T) *testkit.World {
			w := tracked(t)
			w.Git.Write("notes/a", "local edit")
			w.Git.Remove("notes/b")
			return w
		},
		Op: func(w *testkit.World, e *engine.Engine) error {
			_, err := restoreIn(w, e, w.Git, "", "notes")
			return err
		},
		Between: func(w *testkit.World) { w.Save(w.Plain) },
		Stopped: func(t *testing.T, w *testkit.World, _ string) {
			for _, c := range []string{"a 1", "local edit"} {
				wantNotLost(t, w, "notes/a", c)
			}
			wantNotLost(t, w, "notes/b", "b 1")
			if got := testkit.WouldAdd(t, w.Git.Root); !slices.Equal(got, []string{"src/main.go"}) {
				t.Errorf("git add -A stages %q", got)
			}
		},
		Check: func(t *testing.T, w *testkit.World, _ string) {
			wantFiles(t, w.Git, files{"notes/a": "a 1", "notes/b": "b 1", "AGENTS.md": "agents 1"})
			if got := w.Contents(w.Git, "notes/a"); !slices.Contains(got, "local edit") {
				t.Errorf("the replaced edit is not saved: %q", got)
			}
			if left := tidy(t, w); len(left) != 0 {
				t.Errorf("needs attention: %q", left)
			}
			wantSettled(t, w, map[string][]string{"notes/a": {"a 1", "local edit"}})
		},
	}.AtEveryStep(t)
}

// Cleaning up is stopped at every step, while an editor that still has the old file
// open writes to it.
func TestTidyCrashEverywhere(t *testing.T) {
	const late = "local edit and more"
	testkit.Crash{
		Setup: func(t *testing.T) *testkit.World {
			w := tracked(t)
			w.Git.Write("notes/a", "local edit")
			w.Git.Write("notes/b", "local edit")
			h := openForAppend(t, w, "notes/b")
			restore(t, w, "", "notes/a")
			w.Now = w.Now.Add(time.Minute) // so that they come in the same order each time
			restore(t, w, "", "notes/b")
			if _, err := h.WriteString(" and more"); err != nil {
				t.Fatal(err)
			}
			w.Now = w.Now.Add(25 * time.Hour)
			return w
		},
		Op: func(w *testkit.World, e *engine.Engine) error {
			_, err := e.Tidy(w.Project(e, w.Git))
			return err //nolint:wrapcheck // a test
		},
		Between: func(w *testkit.World) { w.Save(w.Plain) },
		Stopped: func(t *testing.T, w *testkit.World, _ string) {
			wantNotLost(t, w, "notes/a", "local edit")
			wantNotLost(t, w, "notes/b", late)
		},
		Check: func(t *testing.T, w *testkit.World, _ string) {
			wantSettled(t, w, map[string][]string{"notes/a": {"a 1", "local edit"}, "notes/b": {"b 1", late}})
		},
	}.AtEveryStep(t)
}

func openForAppend(t *testing.T, w *testkit.World, rel string) *os.File {
	t.Helper()
	h, err := os.OpenFile(filepath.Join(w.Git.Root, rel), os.O_WRONLY|os.O_APPEND, 0)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = h.Close() })
	return h
}

func TestRestoreEditorAtEveryStep(t *testing.T) {
	setup := func(t *testing.T) *testkit.World {
		w := tracked(t)
		w.Git.Write("notes/a", "local edit")
		w.Git.Remove("notes/b")
		return w
	}
	var steps []string
	w := setup(t)
	e := w.Engine()
	e.Step = func(name string) error {
		steps = append(steps, name)
		return nil
	}
	if _, err := restoreIn(w, e, w.Git, "", "notes"); err != nil {
		t.Fatal(err)
	}
	var names []string
	for _, s := range steps {
		names = append(names, s+" by rename", s+" in place", s+" through an open file")
	}
	testkit.Each(t, names, func(t *testing.T, i int) {
		w := setup(t)
		e := w.Engine()
		n := 0
		h := openForAppend(t, w, "notes/a")
		wrote := map[string]string{"notes/a": "by the editor in notes/a", "notes/b": "by the editor in notes/b"}
		if i%3 == 2 {
			wrote = map[string]string{"notes/a": "local edit by the editor"}
		}
		e.Step = func(string) error {
			if n == i/3 && i%3 == 2 {
				if _, err := h.WriteString(" by the editor"); err != nil {
					t.Error(err)
				}
			} else if n == i/3 {
				for _, rel := range []string{"notes/a", "notes/b"} {
					full := filepath.Join(w.Git.Root, rel)
					if i%3 == 0 {
						w.Git.Write("notes/tmp", "by the editor in "+rel)
						if err := os.Rename(filepath.Join(w.Git.Root, "notes/tmp"), full); err != nil {
							t.Error(err)
						}
					} else if err := os.WriteFile(full, []byte("by the editor in "+rel), 0o600); err != nil {
						t.Error(err)
					}
				}
			}
			n++
			return nil
		}
		_, err := restoreIn(w, e, w.Git, "", "notes") // may refuse
		for rel, content := range wrote {
			wantNotLost(t, w, rel, content)
		}
		wantNotLost(t, w, "notes/a", "a 1")
		want := map[string][]string{}
		for rel, content := range wrote {
			want[rel] = []string{content}
		}
		wantSettled(t, w, want)
		if t.Failed() {
			t.Logf("Restore = %v", err)
		}
	})
}

func TestRestoreLatestIsPinned(t *testing.T) {
	t.Parallel()
	w := tracked(t)
	before := headOf(t, w)
	w.Git.Write("notes/a", "local edit")
	w.Git.Write("AGENTS.md", "other edit")
	r := restore(t, w, "", "notes/a")
	wantFiles(t, w.Git, files{"notes/a": "a 1", "AGENTS.md": "other edit"})
	if string(r.Backup) == before || !slices.Equal(r.Restored, []string{"notes/a"}) {
		t.Errorf("report = %+v", r)
	}
	if got := w.Contents(w.Git, "notes/a"); !slices.Contains(got, "local edit") {
		t.Errorf("saved contents = %q", got)
	}
	if got := w.Contents(w.Git, "AGENTS.md"); slices.Contains(got, "other edit") {
		t.Error("a file that is not replaced was saved too")
	}
	// The backup is not "the last save": a second restore changes nothing.
	r = restore(t, w, "", "notes/a")
	wantFiles(t, w.Git, files{"notes/a": "a 1"})
	if len(r.Restored) != 0 {
		t.Errorf("report = %+v", r)
	}
	// But it can be asked for.
	v, err := w.Engine().Store.Log(w.Git.Key, "notes/a", 1)
	if err != nil || len(v) != 1 {
		t.Fatalf("Log = %+v, %v", v, err)
	}
	restore(t, w, string(v[0].ID), "notes/a")
	wantFiles(t, w.Git, files{"notes/a": "local edit"})
}

// What a restore replaced becomes "the last save" once the user puts it back and
// saves it, although the store has the same files already.
func TestRestoreAfterSavingTheBackupAgain(t *testing.T) {
	t.Parallel()
	w := tracked(t)
	w.Git.Write("notes/a", "local edit")
	restore(t, w, "", "notes/a")
	w.Git.Write("notes/a", "local edit")
	if r := w.Save(w.Git); !r.Made {
		t.Error("nothing was saved")
	}
	if r := w.Save(w.Git); r.Made {
		t.Error("a second save without a change was made")
	}
	w.Git.Remove("notes/a")
	restore(t, w, "")
	wantFiles(t, w.Git, files{"notes/a": "local edit"})
}

func TestRestoreMissingFileRecordsNoDeletion(t *testing.T) {
	t.Parallel()
	w := tracked(t)
	w.Git.Write("notes/a", "local edit")
	w.Git.Remove("notes/b")
	stop := errors.New("stop")
	e := w.Engine()
	e.Step = func(name string) error {
		if name == "committed" {
			return stop
		}
		return nil
	}
	if _, err := restoreIn(w, e, w.Git, "", "notes"); !errors.Is(err, stop) {
		t.Fatal(err)
	}
	if got := w.Saved(w.Git)["notes/b"]; got != "b 1" {
		t.Errorf("saved notes/b = %q", got)
	}
	restore(t, w, "", "notes/b")
	wantFiles(t, w.Git, files{"notes/b": "b 1"})
}

func TestRestoreLateSecretStaysPut(t *testing.T) {
	t.Parallel()
	w := tracked(t)
	w.Git.Write("notes/a", "local edit")
	key := "-----BEGIN " + "PRIVATE KEY-----\nabc\n-----END " + "PRIVATE KEY-----\n"
	e := w.Engine() // the whole key is looked for below: "abc" alone can be in any object ID
	e.Step = func(name string) error {
		if name == "swap" {
			w.Git.Write("notes/a", key)
		}
		return nil
	}
	r, err := restoreIn(w, e, w.Git, "", "notes/a")
	if err != nil {
		t.Fatal(err)
	}
	where := r.Late["notes/a"]
	if b, err := os.ReadFile(where); err != nil || string(b) != key {
		t.Errorf("Late = %q: %q, %v", where, b, err)
	}
	if left := tidy(t, w); !slices.Equal(left, []string{where}) {
		t.Errorf("Tidy reports %q, want %q", left, where)
	}
	w.Now = w.Now.Add(100 * time.Hour)
	w.Save(w.Git)
	if _, err := os.Stat(where); err != nil {
		t.Errorf("the secret is gone: %v", err)
	}
	if objects := testkit.Git(t, w.StoreDir(), "cat-file", "--batch-all-objects", "--batch"); strings.Contains(objects, strings.TrimSpace(key)) {
		t.Error("the secret is in the store")
	}
}

func TestRestoreLateEditIsSaved(t *testing.T) {
	t.Parallel()
	w := tracked(t)
	w.Git.Write("notes/a", "local edit")
	e := w.Engine()
	e.Step = func(name string) error {
		if name == "swap" {
			w.Git.Write("notes/a", "late edit")
		}
		return nil
	}
	r, err := restoreIn(w, e, w.Git, "", "notes/a")
	if err != nil {
		t.Fatal(err)
	}
	wantFiles(t, w.Git, files{"notes/a": "a 1"})
	if got := w.Contents(w.Git, "notes/a"); !slices.Equal(got, []string{"a 1", "late edit", "local edit"}) {
		t.Errorf("saved contents = %q", got)
	}
	restore(t, w, r.Late["notes/a"], "notes/a")
	wantFiles(t, w.Git, files{"notes/a": "late edit"})
}

func TestRestoreRefusesFirst(t *testing.T) {
	t.Parallel()
	mkdir := func(t *testing.T, p string) {
		t.Helper()
		if err := os.MkdirAll(p, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	for name, c := range map[string]struct {
		change  func(t *testing.T, w *testkit.World)
		version string
		path    string
	}{
		"folder in the way": {path: "notes", change: func(t *testing.T, w *testkit.World) {
			w.Git.Remove("notes/a")
			mkdir(t, filepath.Join(w.Git.Root, "notes/a"))
		}},
		"file in the way": {path: "notes", change: func(_ *testing.T, w *testkit.World) {
			w.Git.Remove("notes")
			w.Git.Write("notes", "a file")
		}},
		"symlink in the way": {path: "notes/a", change: func(t *testing.T, w *testkit.World) {
			w.Git.Remove("notes/a")
			if err := os.Symlink("b", filepath.Join(w.Git.Root, "notes/a")); err != nil {
				t.Fatal(err)
			}
		}},
		"nested checkout": {path: "notes/a", change: func(t *testing.T, w *testkit.World) {
			w.Git.Remove("notes/a")
			testkit.Git(t, w.Git.Root, "init", "-q", "notes")
		}},
		"unknown version":     {path: "notes/a", version: "0123abcd"},
		"path not in version": {path: "notes/never"},
		"no path":             {version: "HEAD"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			w := tracked(t)
			w.Git.Write("notes/b", "local edit")
			if c.change != nil {
				c.change(t, w)
			}
			var paths []string
			if c.path != "" {
				paths = []string{c.path}
			}
			before, head := w.Git.Snapshot(), headOf(t, w)
			if r, err := restoreIn(w, w.Engine(), w.Git, c.version, paths...); err == nil {
				t.Errorf("Restore succeeded: %+v", r)
			}
			if d := testkit.Diff(before, w.Git.Snapshot()); len(d) != 0 {
				t.Errorf("changed:\n%s", strings.Join(d, "\n"))
			}
			if headOf(t, w) != head {
				t.Error("something was saved")
			}
		})
	}
}

func TestRestoreRefusesCollidingNames(t *testing.T) {
	t.Parallel()
	if runtime.GOOS != "darwin" {
		t.Skip("these are different files on Linux")
	}
	w := tracked(t)
	old := headOf(t, w)
	if err := os.Rename(filepath.Join(w.Git.Root, "notes/a"), filepath.Join(w.Git.Root, "notes/A")); err != nil {
		t.Fatal(err)
	}
	w.Git.Write("notes/A", "under a new name")
	w.Save(w.Git)
	if _, err := restoreIn(w, w.Engine(), w.Git, old, "notes/a"); err == nil || !strings.Contains(err.Error(), "notes/A") {
		t.Errorf("err = %v", err)
	}
	wantFiles(t, w.Git, files{"notes/A": "under a new name"})
}

func TestRestoreHiddenBeforeCreated(t *testing.T) {
	t.Parallel()
	w := tracked(t)
	w.Git.Remove("AGENTS.md")
	w.Git.Write(".gitignore", "!AGENTS.md\n")
	_, err := restoreIn(w, w.Engine(), w.Git, "")
	var visible *hide.VisibleError
	if !errors.As(err, &visible) || w.Git.Read("AGENTS.md") != "(missing)" {
		t.Errorf("Restore = %v, AGENTS.md = %q", err, w.Git.Read("AGENTS.md"))
	}
	// The rule appears at the last moment.
	w = tracked(t)
	w.Git.Remove("AGENTS.md")
	e := w.Engine()
	e.Step = func(name string) error {
		if name == "swap" {
			w.Git.Write(".gitignore", "!AGENTS.md\n")
		}
		return nil
	}
	if _, err := restoreIn(w, e, w.Git, ""); !errors.As(err, &visible) || w.Git.Read("AGENTS.md") != "(missing)" {
		t.Errorf("Restore = %v, AGENTS.md = %q", err, w.Git.Read("AGENTS.md"))
	}
}

func TestRestoreInAFolderThatBecameARepository(t *testing.T) {
	t.Parallel()
	for _, step := range []string{"hidden", "swap"} {
		w := tracked(t)
		w.Plain.Remove("todo/x")
		e := during(w, step, func() { testkit.Git(t, w.Plain.Root, "init", "-q") })
		if _, err := restoreIn(w, e, w.Plain, ""); !errors.Is(err, engine.ErrMoved) {
			t.Errorf("%s: Restore = %v, want ErrMoved", step, err)
		}
		if got := w.Plain.Read("todo/x"); got != "(missing)" {
			t.Errorf("%s: todo/x = %q", step, got)
		}
	}
}

func TestRestoreFolderKeepsNewer(t *testing.T) {
	t.Parallel()
	w := tracked(t)
	old := headOf(t, w)
	w.Git.Write("notes/a", "a 2")
	w.Git.Write("notes/newer", "n")
	w.Git.Write("notes/d/deep", "n")
	w.Git.Write("notes/.DS_Store", "n")
	w.Save(w.Git)
	r := restore(t, w, old[:10], "notes")
	wantFiles(t, w.Git, files{"notes/a": "a 1", "notes/b": "b 1", "notes/newer": "n", "notes/d/deep": "n"})
	if !slices.Equal(r.Newer, []string{"notes/d/deep", "notes/newer"}) || !slices.Equal(r.Restored, []string{"notes/a"}) {
		t.Errorf("report = %+v", r)
	}
}

func TestRestoreUntrackedPath(t *testing.T) {
	t.Parallel()
	w := tracked(t)
	old := headOf(t, w)
	if err := untrack("AGENTS.md")(w, w.Engine()); err != nil {
		t.Fatal(err)
	}
	w.Git.Remove("AGENTS.md")
	restore(t, w, old, "AGENTS.md")
	wantFiles(t, w.Git, files{"AGENTS.md": "agents 1"})
	if got := testkit.WouldAdd(t, w.Git.Root); !slices.Equal(got, []string{"src/main.go"}) {
		t.Errorf("git add -A stages %q", got)
	}
	wantTracked(t, w, w.Git, "AGENTS.md", "notes")
	if got := testkit.Search(t, w.Git.Root, "agents 1"); len(got) != 1 {
		t.Errorf("search finds %q", got)
	}
}

func TestRestoreNeverReplacesWhatItCannotSave(t *testing.T) {
	t.Parallel()
	w := tracked(t)
	key := "-----BEGIN " + "PRIVATE KEY-----\nabc\n-----END " + "PRIVATE KEY-----\n"
	w.Git.Write("notes/a", key)
	w.Git.Write("notes/b", "local edit")
	r := restore(t, w, "", "notes")
	wantFiles(t, w.Git, files{"notes/a": key, "notes/b": "b 1"})
	if r.Unsaved["notes/a"] != capture.LikelySecret || len(r.Unsaved) != 1 {
		t.Errorf("report = %+v", r)
	}
	w.Ask = yes{}
	restore(t, w, "", "notes")
	wantFiles(t, w.Git, files{"notes/a": "a 1"})
}

func TestRestoreWithUnknownSaves(t *testing.T) {
	t.Parallel()
	w := tracked(t)
	other := filepath.Join(t.TempDir(), "other")
	testkit.Git(t, w.StoreDir(), "clone", "-q", w.Remote, other)
	testkit.Git(t, other, "commit", "-q", "--allow-empty", "-m", "elsewhere")
	testkit.Git(t, other, "push", "-q", "origin", "main")
	there := testkit.Git(t, w.Remote, "rev-parse", "main")
	w.Git.Write("notes/a", "local edit")
	r := restore(t, w, "", "notes/a")
	wantFiles(t, w.Git, files{"notes/a": "a 1"})
	if r.Push != history.UnknownSaves || testkit.Git(t, w.Remote, "rev-parse", "main") != there {
		t.Errorf("report = %+v", r)
	}
}

func TestTidyKeepsForADay(t *testing.T) {
	t.Parallel()
	w := tracked(t)
	w.Git.Write("notes/a", "local edit")
	w.Git.Write("notes/b", "local edit")
	h, err := os.OpenFile(filepath.Join(w.Git.Root, "notes/b"), os.O_WRONLY|os.O_APPEND, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = h.Close() }()
	restore(t, w, "", "notes")
	kept := func() int {
		n := 0
		for name := range w.Git.Snapshot() {
			if strings.HasPrefix(name, ".git/aimd/restore-") && strings.HasSuffix(name, "/content") {
				n++
			}
		}
		return n
	}
	start := w.Now
	w.Now = start.Add(23 * time.Hour)
	if left := tidy(t, w); len(left) != 0 || kept() != 2 {
		t.Errorf("after 23 h: %d kept, reported %q", kept(), left)
	}
	if _, err := h.WriteString(" and more"); err != nil {
		t.Fatal(err)
	}
	w.Now = start.Add(25 * time.Hour)
	// The changed one is saved like any late edit, and can go then.
	if left := tidy(t, w); len(left) != 0 {
		t.Errorf("reported %q", left)
	}
	if got := w.Contents(w.Git, "notes/b"); !slices.Contains(got, "local edit and more") {
		t.Errorf("saved contents = %q", got)
	}
	tidy(t, w)
	if kept() != 0 {
		t.Errorf("after 25 h: %d kept", kept())
	}
	wantFiles(t, w.Git, files{"notes/a": "a 1", "notes/b": "b 1"})
}

func relocate(w *testkit.World, f *testkit.Folder, to string) error {
	_, err := w.Engine().Relocate(f.Key, to)
	return err //nolint:wrapcheck // compared by tests
}

func move(t *testing.T, f *testkit.Folder) {
	t.Helper()
	if err := os.Rename(f.Root, f.Root+"-moved"); err != nil {
		t.Fatal(err)
	}
	f.Root += "-moved"
}

func TestRelocate(t *testing.T) {
	t.Parallel()
	t.Run("moved", func(t *testing.T) {
		t.Parallel()
		w := tracked(t)
		for _, f := range []*testkit.Folder{w.Git, w.Plain} {
			move(t, f)
			if err := relocate(w, f, f.Root); err != nil {
				t.Fatal(err)
			}
			f.Write("notes/a", "after the move")
			f.Write("todo/x", "after the move")
			w.Save(f)
			if got := w.Saved(f); got["notes/a"] != "after the move" && got["todo/x"] != "after the move" {
				t.Errorf("saved = %q", got)
			}
		}
	})
	t.Run("cloned again in the same place", func(t *testing.T) {
		t.Parallel()
		w := tracked(t)
		old := *w.Git
		move(t, &old)
		if err := os.Mkdir(w.Git.Root, 0o755); err != nil {
			t.Fatal(err)
		}
		testkit.Git(t, w.Git.Root, "init", "-q")
		testkit.Git(t, w.Git.Root, "remote", "add", "origin", "git@example.com:me/app.git")
		if err := relocate(w, w.Git, w.Git.Root); err != nil {
			t.Fatal(err)
		}
		restore(t, w, "")
		wantFiles(t, w.Git, files{"notes/a": "a 1", "AGENTS.md": "agents 1"})
		if got := testkit.WouldAdd(t, w.Git.Root); len(got) != 0 {
			t.Errorf("git add -A stages %q", got)
		}
	})
	t.Run("record lost", func(t *testing.T) {
		t.Parallel()
		w := tracked(t)
		if err := os.Remove(filepath.Join(w.Home, "record.json")); err != nil {
			t.Fatal(err)
		}
		if err := relocate(w, w.Git, w.Git.Root); err != nil {
			t.Fatal(err)
		}
		w.Save(w.Git)
	})
	t.Run("became a repository", func(t *testing.T) {
		t.Parallel()
		w := tracked(t)
		testkit.Git(t, w.Plain.Root, "init", "-q")
		if err := relocate(w, w.Plain, w.Plain.Root); err != nil {
			t.Fatal(err)
		}
		w.Save(w.Plain)
		if got := testkit.WouldAdd(t, w.Plain.Root); len(got) != 0 {
			t.Errorf("git add -A stages %q", got)
		}
	})
	t.Run("no longer a repository", func(t *testing.T) {
		t.Parallel()
		w := tracked(t)
		if err := os.Rename(filepath.Join(w.Git.Root, ".git"), filepath.Join(t.TempDir(), "git")); err != nil {
			t.Fatal(err)
		}
		if err := relocate(w, w.Git, w.Git.Root); err != nil {
			t.Fatal(err)
		}
		w.Git.Write("notes/a", "without git")
		w.Save(w.Git)
	})
}

func TestRelocateRefuses(t *testing.T) {
	t.Parallel()
	t.Run("wrong folders", func(t *testing.T) {
		t.Parallel()
		w := tracked(t)
		if err := relocate(w, w.Git, w.Plain.Root); err == nil {
			t.Error("another tracked project")
		}
		other := filepath.Join(t.TempDir(), "other")
		testkit.Git(t, t.TempDir(), "init", "-q", other)
		if err := relocate(w, w.Git, other); !errors.Is(err, engine.ErrSecondCopy) && err == nil {
			t.Error("the old place still exists")
		}
		move(t, w.Git)
		if err := relocate(w, w.Git, other); err == nil {
			t.Error("a repository without the remote")
		}
		testkit.Git(t, other, "remote", "add", "origin", "https://example.com/me/else.git")
		if err := relocate(w, w.Git, other); err == nil {
			t.Error("a repository with another remote")
		}
		if err := relocate(w, w.Git, filepath.Join(w.Git.Root, "notes")); err == nil {
			t.Error("a folder inside the project")
		}
		if err := relocate(w, w.Plain, filepath.Join(w.Home, "store")); err == nil {
			t.Error("the store")
		}
		inPlain := filepath.Join(w.Plain.Root, "todo")
		if err := relocate(w, w.Git, inPlain); err == nil {
			t.Error("a folder inside another project")
		}
		if err := relocate(w, &testkit.Folder{Key: "example.com~no~such"}, w.Git.Root); !errors.Is(err, engine.ErrNotTracked) {
			t.Errorf("unknown project: %v", err)
		}
	})
	t.Run("another worktree of a tracked repository", func(t *testing.T) {
		t.Parallel()
		w := tracked(t)
		testkit.Git(t, w.Git.Root, "commit", "-q", "--allow-empty", "-m", "x")
		second := filepath.Join(filepath.Dir(w.Git.Root), "second")
		testkit.Git(t, w.Git.Root, "worktree", "add", "-q", second)
		if err := relocate(w, w.Plain, second); !errors.Is(err, engine.ErrSecondCopy) {
			t.Errorf("err = %v, want ErrSecondCopy", err)
		}
	})
	t.Run("old place still exists", func(t *testing.T) {
		t.Parallel()
		w := tracked(t)
		second := filepath.Join(filepath.Dir(w.Git.Root), "second")
		testkit.Git(t, w.Git.Root, "clone", "-q", w.Git.Root, second)
		testkit.Git(t, second, "remote", "set-url", "origin", "https://example.com/me/app.git")
		if err := relocate(w, w.Git, second); !errors.Is(err, engine.ErrSecondCopy) {
			t.Errorf("err = %v, want ErrSecondCopy", err)
		}
	})
}

func TestRelocateCrashEverywhere(t *testing.T) {
	testkit.Crash{
		Setup: func(t *testing.T) *testkit.World {
			w := tracked(t)
			if err := os.Rename(w.Git.Root, w.Git.Root+"-old"); err != nil {
				t.Fatal(err)
			}
			if err := os.Mkdir(w.Git.Root, 0o755); err != nil {
				t.Fatal(err)
			}
			testkit.Git(t, w.Git.Root, "init", "-q")
			testkit.Git(t, w.Git.Root, "remote", "add", "origin", "git@example.com:me/app.git")
			w.Git.Write("src/main.go", "package main")
			return w
		},
		Op: func(w *testkit.World, e *engine.Engine) error {
			if _, err := e.Relocate(w.Git.Key, w.Git.Root); err != nil {
				return err //nolint:wrapcheck // a test
			}
			_, err := restoreIn(w, e, w.Git, "")
			return err
		},
		Between: func(w *testkit.World) { w.Save(w.Plain) },
		Stopped: func(t *testing.T, w *testkit.World, _ string) {
			if got := testkit.WouldAdd(t, w.Git.Root); !slices.Equal(got, []string{"src/main.go"}) {
				t.Errorf("git add -A stages %q", got)
			}
		},
		Check: func(_ *testing.T, w *testkit.World, _ string) {
			w.Save(w.Git)
			w.WantSaved(w.Git, files{"notes/a": "a 1", "notes/b": "b 1", "AGENTS.md": "agents 1"})
		},
	}.AtEveryStep(t)
}

func TestRestoreNeedsTheSwap(t *testing.T) {
	t.Parallel()
	w := tracked(t)
	w.Git.Write("notes/a", "local edit")
	head := headOf(t, w)
	e := w.Engine()
	e.FailSwap(unix.ENOTSUP)
	if _, err := restoreIn(w, e, w.Git, "", "notes/a"); !errors.Is(err, unix.ENOTSUP) {
		t.Errorf("err = %v", err)
	}
	if headOf(t, w) != head || w.Git.Read("notes/a") != "local edit" {
		t.Error("something changed")
	}
}
