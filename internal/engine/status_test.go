package engine_test

import (
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/CyberSecAuto-Labs/aimd/internal/capture"
	"github.com/CyberSecAuto-Labs/aimd/internal/engine"
	"github.com/CyberSecAuto-Labs/aimd/internal/testkit"
)

func status(t *testing.T, w *testkit.World, f *testkit.Folder) engine.Status {
	t.Helper()
	e := w.Engine()
	st, err := e.Status(w.Project(e, f))
	if err != nil {
		t.Fatalf("Status: %v", err)
	}
	return st
}

// everything describes all files below the folders, with their times.
func everything(t *testing.T, dirs ...string) map[string]string {
	t.Helper()
	found := map[string]string{}
	for _, dir := range dirs {
		err := filepath.WalkDir(dir, func(p string, d fs.DirEntry, err error) error {
			if err != nil {
				return err
			}
			fi, err := d.Info()
			if err != nil {
				return err //nolint:wrapcheck // a test
			}
			found[p] = fmt.Sprint(fi.Mode(), fi.ModTime().UnixNano())
			if fi.Mode().IsRegular() {
				found[p] += fmt.Sprint(" ", fi.Size())
			}
			return nil
		})
		if err != nil {
			t.Fatal(err)
		}
	}
	return found
}

func TestStatusClean(t *testing.T) {
	t.Parallel()
	w := tracked(t)
	for _, f := range []*testkit.Folder{w.Git, w.Plain} {
		st := status(t, w, f)
		if !st.Clean() {
			t.Errorf("%s: %+v", f.Root, st)
		}
	}
}

func TestStatusReportsChanges(t *testing.T) {
	t.Parallel()
	w := tracked(t)
	w.Git.Write("notes/a", "a 2")
	w.Git.Write("notes/new", "n")
	w.Git.Write("notes/.env", "TOKEN=1")
	w.Git.Remove("AGENTS.md")
	if err := os.Symlink("a", filepath.Join(w.Git.Root, "notes/link")); err != nil {
		t.Fatal(err)
	}
	st := status(t, w, w.Git)
	if !slices.Equal(st.Changed, []string{"notes/a"}) || !slices.Equal(st.New, []string{"notes/new"}) {
		t.Errorf("Changed = %q, New = %q", st.Changed, st.New)
	}
	if !maps.Equal(st.Skipped, map[string]capture.Reason{"notes/link": capture.Link}) || st.Held["notes/.env"] != capture.LikelySecret {
		t.Errorf("Held = %v, Skipped = %v", st.Held, st.Skipped)
	}
	if !slices.Equal(st.Deleted, []string{"AGENTS.md"}) {
		t.Errorf("Deleted = %q", st.Deleted)
	}
	w.Git.Remove("notes/b")
	if st := status(t, w, w.Git); len(st.Deleted) != 0 || st.Held["AGENTS.md"] != capture.Deleted || st.Held["notes/b"] != capture.Deleted {
		t.Errorf("two files gone: Deleted = %q, Held = %v", st.Deleted, st.Held)
	}
}

func TestStatusWritesNothing(t *testing.T) {
	t.Parallel()
	w := tracked(t)
	w.Git.Write("notes/a", "local edit")
	w.Git.Write("notes/b", "local edit")
	h := openForAppend(t, w, "notes/b")
	restore(t, w, "", "notes")
	if _, err := h.WriteString(" and more"); err != nil {
		t.Fatal(err)
	}
	w.Git.Write("notes/a", "a 2")
	w.Git.Write("notes/.env", "TOKEN=1")
	w.Git.Remove("AGENTS.md")
	w.Ask = yes{} // must not be asked
	w.Now = w.Now.Add(48 * time.Hour)
	before := everything(t, w.Git.Root, w.Home, w.Remote)
	st := status(t, w, w.Git)
	if d := testkit.Diff(before, everything(t, w.Git.Root, w.Home, w.Remote)); len(d) != 0 {
		t.Errorf("changed:\n%s", strings.Join(d, "\n"))
	}
	if len(st.Leftovers) != 1 || st.Leftovers[0].Note.Path != "notes/b" {
		t.Errorf("Leftovers = %+v, want the late edit", st.Leftovers)
	}
}

// The staging folder is not removed under the feet of a save that runs meanwhile.
func TestStatusLeavesTheEmptyStagingFolder(t *testing.T) {
	t.Parallel()
	w := tracked(t)
	stage := filepath.Join(w.Plain.Root, ".aimd-restore")
	if err := os.Mkdir(stage, 0o700); err != nil {
		t.Fatal(err)
	}
	status(t, w, w.Plain)
	if _, err := os.Stat(stage); err != nil {
		t.Error(err)
	}
}

func TestStatusWhileAnotherAimdWorks(t *testing.T) {
	t.Parallel()
	w := tracked(t)
	testkit.HoldLock(t, w.StoreDir())
	start := time.Now()
	status(t, w, w.Git)
	if d := time.Since(start); d > 5*time.Second {
		t.Errorf("Status waited %v", d)
	}
}

func TestStatusBranchWarning(t *testing.T) {
	t.Parallel()
	w := tracked(t)
	g := func(args ...string) { testkit.Git(t, w.Git.Root, args...) }
	g("commit", "-q", "--allow-empty", "-m", "start")
	g("checkout", "-q", "-b", "other")
	g("add", "-f", "AGENTS.md")
	g("commit", "-q", "-m", "public")
	g("checkout", "-q", "main")
	w.Git.Write("AGENTS.md", "agents 1")
	if st := status(t, w, w.Git); !slices.Equal(st.OtherBranches["AGENTS.md"], []string{"other"}) || st.Clean() {
		t.Errorf("OtherBranches = %q", st.OtherBranches)
	}
}

func TestStatusReportsWhatGitSees(t *testing.T) {
	t.Parallel()
	w := tracked(t)
	w.Git.Write(".gitignore", "!AGENTS.md\n!/.ignore\n")
	testkit.Git(t, w.Git.Root, "add", "-f", "notes/a")
	st := status(t, w, w.Git)
	if !slices.Equal(st.Visible, []string{"AGENTS.md"}) || !slices.Equal(st.InGit, []string{"notes/a"}) {
		t.Errorf("Visible = %q, InGit = %q", st.Visible, st.InGit)
	}
	if len(st.Warnings) != 1 || !strings.Contains(st.Warnings[0], ".ignore") {
		t.Errorf("Warnings = %q, want one about .ignore", st.Warnings)
	}
}

func TestStatusSearchRules(t *testing.T) {
	t.Parallel()
	for name, change := range map[string]func(f *testkit.Folder){
		"gone":               func(f *testkit.Folder) { f.Remove(".ignore") },
		"the project's own":  func(f *testkit.Folder) { f.Write(".ignore", "*.log\n") },
		"one line gone":      func(f *testkit.Folder) { f.Write(".ignore", strings.Replace(f.Read(".ignore"), "!/notes/**\n", "", 1)) },
		"something else too": func(f *testkit.Folder) { f.Write(".ignore", f.Read(".ignore")+"*.log\n") },
		// The next save adds a rule for it, but everything tracked is found already.
		"something new to leave out": func(f *testkit.Folder) { f.Write("notes/.env", "TOKEN=1") },
	} {
		w := tracked(t)
		change(w.Git)
		if st := status(t, w, w.Git); (len(st.Warnings) == 0) != strings.HasPrefix(name, "something") {
			t.Errorf("%s: Warnings = %q", name, st.Warnings)
		}
	}
}

func TestStatusUnpushed(t *testing.T) {
	t.Parallel()
	w := tracked(t)
	if err := os.Rename(w.Remote, w.Remote+"-away"); err != nil {
		t.Fatal(err)
	}
	w.Git.Write("notes/a", "a 2")
	w.Save(w.Git)
	if st := status(t, w, w.Git); st.Unpushed != 1 || st.UnknownSaves || st.Clean() {
		t.Errorf("Unpushed = %d, UnknownSaves = %v", st.Unpushed, st.UnknownSaves)
	}
}

func TestStatusRefuses(t *testing.T) {
	t.Parallel()
	w := tracked(t)
	other := &testkit.Folder{T: t, Root: filepath.Join(filepath.Dir(w.Git.Root), "other")}
	testkit.Git(t, filepath.Dir(other.Root), "init", "-q", other.Root)
	e := w.Engine()
	if _, err := e.Status(w.Project(e, other)); !errors.Is(err, engine.ErrNotTracked) {
		t.Errorf("Status = %v, want ErrNotTracked", err)
	}
}

func TestProjects(t *testing.T) {
	t.Parallel()
	w := tracked(t)
	if err := os.Rename(w.Plain.Root, w.Plain.Root+"-away"); err != nil {
		t.Fatal(err)
	}
	got, err := w.Engine().Projects()
	if err != nil || len(got) != 2 {
		t.Fatalf("Projects = %+v, %v", got, err)
	}
	byKey := map[string]engine.Known{}
	for _, k := range got {
		byKey[k.Key] = k
	}
	app, plain := byKey[w.Git.Key], byKey[w.Plain.Key]
	if app.Problem != nil || app.Root != w.Git.Root || len(app.Tracked) != 2 || !app.Git {
		t.Errorf("app = %+v", app)
	}
	if !errors.Is(plain.Problem, engine.ErrMoved) || plain.Root != w.Plain.Root || plain.Name != "plain" {
		t.Errorf("plain = %+v", plain)
	}
	// A new machine knows no folders yet.
	if err := os.Remove(filepath.Join(w.Home, "record.json")); err != nil {
		t.Fatal(err)
	}
	if got, err = w.Engine().Projects(); err != nil || len(got) != 2 || got[0].Root != "" || !errors.Is(got[0].Problem, engine.ErrMoved) {
		t.Errorf("without a record: %+v, %v", got, err)
	}
}

func forget(w *testkit.World, f *testkit.Folder, fromStore bool) (engine.Report, error) {
	return w.Engine().Forget(engine.Project{Key: f.Key}, fromStore) //nolint:wrapcheck // compared by tests
}

func TestForget(t *testing.T) {
	t.Parallel()
	for _, fromStore := range []bool{false, true} {
		w := tracked(t)
		w.Git.Write("notes/a", "a 2")
		own := func() (files map[string]string) {
			files = w.Git.Snapshot()
			maps.DeleteFunc(files, func(p, _ string) bool { return strings.HasPrefix(p, ".git") || p == ".ignore" || p == "" })
			return files
		}
		before, saved, other := own(), w.Saved(w.Git), w.Saved(w.Plain)
		if _, err := forget(w, w.Git, fromStore); err != nil {
			t.Fatal(err)
		}
		if d := testkit.Diff(before, own()); len(d) != 0 {
			t.Errorf("changed:\n%s", strings.Join(d, "\n"))
		}
		if got := testkit.WouldAdd(t, w.Git.Root); !slices.Equal(got, []string{"AGENTS.md", "notes/a", "notes/b", "src/main.go"}) {
			t.Errorf("git add -A stages %q, want everything", got)
		}
		if got := w.Git.Read(".git/info/exclude") + w.Git.Read(".ignore"); strings.Contains(got, "aimd") || strings.Contains(got, "notes") {
			t.Errorf("still in the files: %q", got)
		}
		if fromStore {
			saved = map[string]string{}
		}
		w.WantSaved(w.Git, saved)
		w.WantSaved(w.Plain, other)
		if got := w.Contents(w.Git, "notes/a"); !slices.Contains(got, "a 1") {
			t.Errorf("not in the history any more: %q", got)
		}
		if here, there := headOf(t, w), strings.TrimSpace(testkit.Git(t, w.Remote, "rev-parse", "main")); here != there {
			t.Error("not pushed")
		}
		known, err := w.Engine().Projects()
		if err != nil {
			t.Fatal(err)
		}
		if i := slices.IndexFunc(known, func(k engine.Known) bool { return k.Key == w.Git.Key }); i >= 0 && (fromStore || known[i].Root != "") {
			t.Errorf("still known: %+v", known[i])
		}
	}
}

func TestForgetWithoutItsFolder(t *testing.T) {
	t.Parallel()
	w := tracked(t)
	if err := os.Rename(w.Git.Root, w.Git.Root+"-away"); err != nil {
		t.Fatal(err)
	}
	// Somebody else's folder is there now.
	testkit.Git(t, filepath.Dir(w.Git.Root), "init", "-q", w.Git.Root)
	w.Git.Write(".git/info/exclude", "mine\n")
	w.Git.Write(".ignore", "mine\n")
	before := w.Git.Snapshot()
	if _, err := forget(w, w.Git, true); err != nil {
		t.Fatal(err)
	}
	if d := testkit.Diff(before, w.Git.Snapshot()); len(d) != 0 {
		t.Errorf("changed:\n%s", strings.Join(d, "\n"))
	}
	w.WantSaved(w.Git, map[string]string{})
}

// A project whose remote changed can only go on as a new one.
func TestForgetAfterTheRemoteChanged(t *testing.T) {
	t.Parallel()
	w := tracked(t)
	testkit.Git(t, w.Git.Root, "remote", "set-url", "origin", "https://example.com/me/renamed.git")
	if _, err := forget(w, w.Git, false); err != nil {
		t.Fatal(err)
	}
	w.Track(w.Git, "notes")
	wantNotStaged(t, w.Git.Root, "notes")
	if got := testkit.BranchFiles(t, w.StoreDir(), "example.com~me~renamed"); got["notes/a"] != "a 1" {
		t.Errorf("saved = %q", got)
	}
}

func TestForgetKeepsReplacedFiles(t *testing.T) {
	t.Parallel()
	w := tracked(t)
	w.Plain.Write("todo/x", "local edit")
	if _, err := restoreIn(w, w.Engine(), w.Plain, "", "todo"); err != nil {
		t.Fatal(err)
	}
	r, err := forget(w, w.Plain, false)
	if err != nil {
		t.Fatal(err)
	}
	if len(r.Warnings) != 1 || !strings.Contains(r.Warnings[0], ".aimd-restore") {
		t.Errorf("Warnings = %q", r.Warnings)
	}
}

func TestForgetCrashEverywhere(t *testing.T) {
	testkit.Crash{
		Setup: tracked,
		Op: func(w *testkit.World, e *engine.Engine) error {
			_, err := e.Forget(engine.Project{Key: w.Git.Key}, true)
			return err //nolint:wrapcheck // a test
		},
		Between: func(w *testkit.World) { w.Save(w.Plain) },
		Stopped: func(t *testing.T, w *testkit.World, _ string) { wantFiles(t, w.Git, trackedFiles) },
		Check: func(t *testing.T, w *testkit.World, _ string) {
			wantFiles(t, w.Git, trackedFiles)
			w.WantSaved(w.Git, map[string]string{})
			if known, err := w.Engine().Projects(); err != nil || len(known) != 1 || known[0].Key != w.Plain.Key {
				t.Errorf("Projects = %+v, %v", known, err)
			}
			if got := w.Git.Read(".git/info/exclude"); strings.Contains(got, "notes") {
				t.Errorf("exclude = %q", got)
			}
			if here, there := headOf(t, w), strings.TrimSpace(testkit.Git(t, w.Remote, "rev-parse", "main")); here != there {
				t.Error("not pushed")
			}
		},
	}.AtEveryStep(t)
}
