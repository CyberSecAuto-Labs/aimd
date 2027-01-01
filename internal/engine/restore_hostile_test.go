package engine_test

import (
	"errors"
	"maps"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/CyberSecAuto-Labs/aimd/internal/capture"
	"github.com/CyberSecAuto-Labs/aimd/internal/engine"
	"github.com/CyberSecAuto-Labs/aimd/internal/hide"
	"github.com/CyberSecAuto-Labs/aimd/internal/history"
	"github.com/CyberSecAuto-Labs/aimd/internal/testkit"
)

func mustUntrack(t *testing.T, w *testkit.World, rel string) {
	t.Helper()
	if err := untrack(rel)(w, w.Engine()); err != nil {
		t.Fatal(err)
	}
}

func wantNotStaged(t *testing.T, repo string, private ...string) {
	t.Helper()
	got := testkit.WouldAdd(t, repo)
	for _, p := range private {
		if slices.ContainsFunc(got, func(g string) bool { return g == p || strings.HasPrefix(g, p+"/") }) {
			t.Errorf("git add -A stages %q", got)
		}
	}
}

// A rule that hides a file must not go before a better one is known to work.
func TestFailedRestoreKeepsWhatIsHidden(t *testing.T) {
	t.Parallel()
	w := tracked(t)
	old := headOf(t, w)
	mustUntrack(t, w, "notes")
	w.Track(w.Git, "notes/a")
	w.Git.Remove("notes/b")
	w.Git.Write(".gitignore", "!/notes/\n")
	wantNotStaged(t, w.Git.Root, "notes/a")
	_, err := restoreIn(w, w.Engine(), w.Git, old, "notes")
	var visible *hide.VisibleError
	if !errors.As(err, &visible) {
		t.Errorf("Restore = %v, want a VisibleError", err)
	}
	wantNotStaged(t, w.Git.Root, "notes/a")
}

// What git already has would show up there with its private content.
func TestRestoreIntoTheProjectsGit(t *testing.T) {
	t.Parallel()
	w := tracked(t)
	w.Git.Write("AGENTS.md", "public")
	testkit.Git(t, w.Git.Root, "add", "-f", "AGENTS.md")
	for _, paths := range [][]string{{"AGENTS.md"}, nil} {
		r := restore(t, w, "", paths...)
		if !slices.Equal(r.InGit, []string{"AGENTS.md"}) || len(r.Restored) != 0 {
			t.Errorf("%q: report = %+v", paths, r)
		}
		w.Git.Remove("AGENTS.md")
	}
	if got := w.Git.Read("AGENTS.md"); got != "(missing)" {
		t.Errorf("AGENTS.md = %q", got)
	}
	// Added at the last moment.
	w.Git.Remove("notes/a")
	e := during(w, "swap", func() {
		w.Git.Write("notes/a", "public")
		testkit.Git(t, w.Git.Root, "add", "-f", "notes/a")
		w.Git.Remove("notes/a")
	})
	if _, err := restoreIn(w, e, w.Git, "", "notes/a"); err == nil || w.Git.Read("notes/a") != "(missing)" {
		t.Errorf("Restore = %v, notes/a = %q", err, w.Git.Read("notes/a"))
	}
}

func TestRestoreOldIgnoreFile(t *testing.T) {
	t.Parallel()
	w := tracked(t)
	w.Git.Write("notes/.gitignore", "!a\n")
	w.Save(w.Git)
	old := headOf(t, w)
	w.Git.Remove("notes/.gitignore")
	restore(t, w, "", "notes/.gitignore") // harmless in a hidden folder
	wantNotStaged(t, w.Git.Root, "notes")

	w.Git.Remove("notes/.gitignore")
	mustUntrack(t, w, "notes")
	w.Track(w.Git, "notes/a")
	if _, err := restoreIn(w, w.Engine(), w.Git, old, "notes/.gitignore"); err == nil {
		t.Error("Restore succeeded")
	}
	wantNotStaged(t, w.Git.Root, "notes/a")
}

// Git adds the files of a git folder that is not called .git.
func TestGitFolderInsideTheProject(t *testing.T) {
	t.Parallel()
	w := tracked(t)
	testkit.Git(t, w.Git.Root, "init", "-q", "--separate-git-dir", filepath.Join(w.Git.Root, "metadata"))
	w.Git.Write("notes/a", "edited")
	if _, err := restoreIn(w, w.Engine(), w.Git, "", "notes/a"); !errors.Is(err, engine.ErrRefusedPlace) {
		t.Errorf("Restore = %v, want ErrRefusedPlace", err)
	}
	if got, err := filepath.Glob(filepath.Join(w.Git.Root, "metadata/aimd/restore-*")); err != nil || len(got) != 0 {
		t.Errorf("something was prepared: %q, %v", got, err)
	}
}

func TestRelocateHidesWhatWasReplaced(t *testing.T) {
	t.Parallel()
	w := tracked(t)
	w.Plain.Write("todo/x", "local edit")
	if _, err := restoreIn(w, w.Engine(), w.Plain, "", "todo"); err != nil {
		t.Fatal(err)
	}
	testkit.Git(t, w.Plain.Root, "init", "-q")
	if err := relocate(w, w.Plain, w.Plain.Root); err != nil {
		t.Fatal(err)
	}
	if got := testkit.WouldAdd(t, w.Plain.Root); len(got) != 0 {
		t.Errorf("git add -A stages %q", got)
	}
	copies := func() (n int) {
		for name := range w.Plain.Snapshot() {
			if strings.HasSuffix(name, "/content") {
				n++
			}
		}
		return n
	}
	if n := copies(); n != 1 {
		t.Errorf("%d displaced copies, want 1", n)
	}
	w.Now = w.Now.Add(25 * time.Hour)
	if r := w.Save(w.Plain); len(r.Kept) != 0 || copies() != 0 {
		t.Errorf("a day later: %d copies, reported %+v", copies(), r.Kept)
	}
}

// A repository that appears around a file would add it.
func TestCheckoutAppearsDuringRestore(t *testing.T) {
	t.Parallel()
	for _, c := range []struct{ name, in string }{{"in git", "notes"}, {"in a plain folder", "todo"}, {"above", ".."}} {
		w := tracked(t)
		f, rel := w.Plain, "todo/x"
		if c.in == "notes" {
			f, rel = w.Git, "notes/a"
		}
		f.Remove(rel)
		e := during(w, "swap", func() { testkit.Git(t, f.Root, "init", "-q", c.in) })
		if _, err := restoreIn(w, e, f, "", rel); err == nil || f.Read(rel) != "(missing)" {
			t.Errorf("%s: Restore = %v, %s = %q", c.name, err, rel, f.Read(rel))
		}
	}
}

func TestRestoreLeavesUntrackedFilesAlone(t *testing.T) {
	t.Parallel()
	w := tracked(t)
	old := headOf(t, w)
	mustUntrack(t, w, "notes/a")
	w.Git.Write("notes/a", "mine")
	w.Git.Write("notes/b", "edited")
	r := restore(t, w, old, "notes")
	wantFiles(t, w.Git, files{"notes/a": "mine", "notes/b": "b 1"})
	if !slices.Equal(r.LeftAlone, []string{"notes/a"}) {
		t.Errorf("report = %+v", r)
	}
	if got := w.Contents(w.Git, "notes/a"); slices.Contains(got, "mine") {
		t.Errorf("an untracked file was saved: %q", got)
	}
	// Named itself, it is tracked again.
	restore(t, w, old, "notes/a")
	wantFiles(t, w.Git, files{"notes/a": "a 1"})
	if _, except := trackedPaths(t, w, w.Git); len(except) != 0 {
		t.Errorf("still untracked: %q", except)
	}
}

func TestRestoreInsideAnUntrackedFolder(t *testing.T) {
	t.Parallel()
	w := tracked(t)
	w.Git.Write("notes/d/deep", "deep 1")
	w.Save(w.Git)
	old := headOf(t, w)
	mustUntrack(t, w, "notes/d")
	w.Git.Write("notes/d/deep", "mine")
	if _, err := restoreIn(w, w.Engine(), w.Git, old, "notes/d/deep"); err == nil || !strings.Contains(err.Error(), "notes/d") {
		t.Errorf("Restore = %v", err)
	}
	wantFiles(t, w.Git, files{"notes/d/deep": "mine"})
}

func TestLateWriteToAnUntrackedFile(t *testing.T) {
	t.Parallel()
	w := tracked(t)
	w.Git.Write("notes/a", "local edit")
	h, err := os.OpenFile(filepath.Join(w.Git.Root, "notes/a"), os.O_WRONLY|os.O_APPEND, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = h.Close() }()
	restore(t, w, "", "notes/a")
	mustUntrack(t, w, "notes/a")
	if _, err := h.WriteString(" and more"); err != nil {
		t.Fatal(err)
	}
	r := w.Save(w.Git)
	if len(r.Kept) != 1 || r.Kept[0].Note.Path != "notes/a" {
		t.Errorf("Kept = %+v", r.Kept)
	}
	if got := w.Contents(w.Git, "notes/a"); slices.Contains(got, "local edit and more") {
		t.Errorf("an untracked file was saved: %q", got)
	}
}

func TestPlainProjectsDoNotOverlap(t *testing.T) {
	t.Parallel()
	w := tracked(t)
	base := filepath.Dir(w.Plain.Root)
	second := &testkit.Folder{T: t, Root: filepath.Join(base, "second")}
	second.Write("todo/x", "second")
	w.Track(second, "todo")
	parent := &testkit.Folder{T: t, Root: filepath.Join(base, "parent")}
	parent.Write("sub/y", "y")
	if err := os.Rename(w.Plain.Root, filepath.Join(parent.Root, "sub/todo")); err != nil {
		t.Fatal(err)
	}
	w.Plain.Root = filepath.Join(parent.Root, "sub/todo")
	if err := relocate(w, w.Plain, w.Plain.Root); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(second.Root, second.Root+"-gone"); err != nil {
		t.Fatal(err)
	}
	if err := relocate(w, second, parent.Root); err == nil {
		t.Error("Relocate accepted a folder with another project in it")
	}
}

func TestFirstTrackAroundAnotherProject(t *testing.T) {
	w := tracked(t)
	parent := filepath.Join(filepath.Dir(w.Plain.Root), "parent")
	if err := os.MkdirAll(filepath.Join(parent, "sub"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(w.Plain.Root, filepath.Join(parent, "sub/plain")); err != nil {
		t.Fatal(err)
	}
	if err := relocate(w, w.Plain, filepath.Join(parent, "sub/plain")); err != nil {
		t.Fatal(err)
	}
	t.Chdir(parent)
	if _, err := w.Engine().Track([]string{"sub"}); err == nil {
		t.Error("Track accepted a folder with another project in it")
	}
}

// Many people keep a bare repository beside its worktrees. Git adds nothing there.
func TestWorktreeBesideItsBareRepository(t *testing.T) {
	t.Parallel()
	w := tracked(t)
	top := filepath.Join(filepath.Dir(w.Git.Root), "layout")
	testkit.Git(t, filepath.Dir(top), "init", "-q", "--bare", filepath.Join(top, ".bare"))
	if err := os.WriteFile(filepath.Join(top, ".git"), []byte("gitdir: ./.bare\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	testkit.Git(t, top, "worktree", "add", "-q", "--orphan", "-b", "main", "main")
	f := &testkit.Folder{T: t, Root: filepath.Join(top, "main"), Key: "unused"}
	f.Write("notes", "1")
	w.Track(f, "notes")
	wantNotStaged(t, f.Root, "notes")
}

const anotherSecret = "TOKEN=another-secret-altogether"

func TestOldAnswerDoesNotCoverANewcomer(t *testing.T) {
	t.Parallel()
	w := tracked(t)
	w.Ask = yes{}
	w.Git.Write("notes/.env", "TOKEN=1")
	w.Save(w.Git)
	w.Ask = nil
	w.Git.Remove("notes/.env")
	restore(t, w, "")
	if r := w.Save(w.Git); len(r.Result.Held) != 0 {
		t.Errorf("the restored file is held back: %v", r.Result.Held)
	}
	w.Git.Remove("notes/.env")
	e := during(w, "swap", func() { w.Git.Write("notes/.env", anotherSecret) })
	if r, err := restoreIn(w, e, w.Git, ""); err != nil || !slices.Equal(r.LeftAlone, []string{"notes/.env"}) {
		t.Fatalf("Restore = %+v, %v", r, err)
	}
	if r := w.Save(w.Git); r.Result.Held["notes/.env"] != capture.LikelySecret {
		t.Errorf("Held = %v", r.Result.Held)
	}
	if got := w.Contents(w.Git, "notes/.env"); slices.Contains(got, anotherSecret) {
		t.Error("the new secret was saved")
	}
}

// clone puts a fresh repository with the project's remote at root.
func clone(t *testing.T, root, remote string) *testkit.Folder {
	t.Helper()
	testkit.Git(t, filepath.Dir(root), "init", "-q", root)
	testkit.Git(t, root, "remote", "add", "origin", remote)
	return &testkit.Folder{T: t, Root: root, Key: "example.com~me~app"}
}

const appRemote = "git@example.com:me/app.git"

func TestRelocateToAFreshCloneForgetsAnswers(t *testing.T) {
	t.Parallel()
	w := tracked(t)
	w.Ask = yes{}
	w.Git.Write("notes/.env", "TOKEN=1")
	w.Save(w.Git)
	w.Ask = nil
	move(t, w.Git) // the same folder keeps them
	if err := relocate(w, w.Git, w.Git.Root); err != nil {
		t.Fatal(err)
	}
	if r := w.Save(w.Git); len(r.Result.Held) != 0 {
		t.Errorf("after a move: Held = %v", r.Result.Held)
	}
	move(t, w.Git)
	fresh := clone(t, w.Git.Root+"-fresh", appRemote)
	fresh.Write("notes/.env", anotherSecret)
	if err := os.Rename(w.Git.Root, w.Git.Root+"-gone"); err != nil {
		t.Fatal(err)
	}
	if err := relocate(w, w.Git, fresh.Root); err != nil {
		t.Fatal(err)
	}
	if r := w.Save(fresh); r.Result.Held["notes/.env"] != capture.LikelySecret {
		t.Errorf("in a new clone: Held = %v", r.Result.Held)
	}
	if got := w.Contents(fresh, "notes/.env"); slices.Contains(got, anotherSecret) {
		t.Error("the new secret was saved")
	}
}

// A save that had to hold back everything must not turn a backup into the last save.
func TestHeldDeletionsKeepTheLastSave(t *testing.T) {
	t.Parallel()
	w := tracked(t)
	w.Git.Write("notes/a", "discarded edit")
	restore(t, w, "", "notes/a")
	w.Git.Remove("notes/a", "notes/b")
	if r := w.Save(w.Git); len(r.Result.Held) == 0 {
		t.Fatalf("report = %+v", r)
	}
	restore(t, w, "")
	wantFiles(t, w.Git, files{"notes/a": "a 1", "notes/b": "b 1"})
	if got := w.Contents(w.Git, "notes/a"); !slices.Contains(got, "discarded edit") {
		t.Errorf("the backup is gone: %q", got)
	}
}

func TestRelocateChecksTheOldPlace(t *testing.T) {
	t.Parallel()
	w := tracked(t)
	at := w.Git.Root
	move(t, w.Git)
	clone(t, at, appRemote)
	second := clone(t, at+"-second", appRemote)
	if err := relocate(w, w.Git, second.Root); !errors.Is(err, engine.ErrSecondCopy) {
		t.Errorf("Relocate = %v, want ErrSecondCopy", err)
	}
}

func TestRelocateComparesTheWholeRemote(t *testing.T) {
	t.Parallel()
	w := tracked(t)
	move(t, w.Git)
	other := clone(t, w.Git.Root+"-other", "https://example.com/me~app.git")
	if err := os.Rename(w.Git.Root, w.Git.Root+"-gone"); err != nil {
		t.Fatal(err)
	}
	if err := relocate(w, w.Git, other.Root); err == nil {
		t.Error("Relocate accepted a repository with the same key and another remote")
	}
}

func TestRelocateReportsVisible(t *testing.T) {
	t.Parallel()
	w := tracked(t)
	move(t, w.Git)
	w.Git.Write(".gitignore", "!AGENTS.md\n")
	r, err := w.Engine().Relocate(w.Git.Key, w.Git.Root)
	if err != nil || !slices.Equal(r.Visible, []string{"AGENTS.md"}) {
		t.Errorf("Relocate = %+v, %v; want AGENTS.md reported", r, err)
	}
}

// Linux can save a file and a folder that macOS takes for one name.
func TestRestoreRefusesAFileAndAFolderOfOneName(t *testing.T) {
	t.Parallel()
	if runtime.GOOS != "darwin" {
		t.Skip("these are different names on Linux")
	}
	for _, names := range [][]string{{"notes/a", "notes/A/z"}, {"notes/d/x", "notes/D/y"}} {
		w := tracked(t)
		e := w.Engine()
		head, err := e.Store.Head()
		if err != nil {
			t.Fatal(err)
		}
		info, saved, err := e.Store.Load(head, w.Git.Key)
		if err != nil {
			t.Fatal(err)
		}
		saved = maps.Clone(saved)
		delete(saved, "notes/a")
		for _, name := range names {
			id, err := e.Store.WriteBlob([]byte(name))
			if err != nil {
				t.Fatal(err)
			}
			saved[name] = history.File{Blob: id}
		}
		if _, _, err := e.Store.Commit(history.Change{Parent: head, Key: w.Git.Key, Info: info, Files: saved, Verb: "save", Machine: "linux"}); err != nil {
			t.Fatal(err)
		}
		w.Git.Remove("notes")
		if _, err := restoreIn(w, w.Engine(), w.Git, "", "notes"); err == nil {
			t.Errorf("%q: Restore succeeded", names)
		}
		if got := w.Git.Read("notes/b"); got != "(missing)" {
			t.Errorf("%q: something was restored: %q", names, got)
		}
	}
}

func TestRestoreInAFolderWithAnOddName(t *testing.T) {
	t.Parallel()
	for _, name := range []string{"two  spaces", " a%20b\t"} {
		w := testkit.NewWorld(t)
		f := &testkit.Folder{T: t, Root: filepath.Join(filepath.Dir(w.Plain.Root), name)}
		f.Write("todo", "1")
		w.Track(f, "todo")
		f.Remove("todo")
		if _, err := restoreIn(w, w.Engine(), f, ""); err != nil {
			t.Errorf("%q: %v", name, err)
		}
		wantFiles(t, f, files{"todo": "1"})
	}
}

// Stopped after the last file, a second try still has the rest to do.
func TestRestoreFinishesAnInterruptedOne(t *testing.T) {
	t.Parallel()
	w := tracked(t)
	w.Git.Write("notes/a", "local edit")
	stop := errors.New("stop")
	e := w.Engine()
	e.Step = func(name string) error {
		if name == "swapped" {
			return stop
		}
		return nil
	}
	if _, err := restoreIn(w, e, w.Git, "", "notes/a"); !errors.Is(err, stop) {
		t.Fatal(err)
	}
	r := restore(t, w, "", "notes/a")
	if r.Push != history.Pushed || strings.TrimSpace(testkit.Git(t, w.Remote, "rev-parse", "main")) != headOf(t, w) {
		t.Errorf("the backup is not pushed: %+v", r)
	}
	if st := testkit.Git(t, w.StoreDir(), "status", "--porcelain"); st != "" {
		t.Errorf("the readable copies are old:\n%s", st)
	}
}
