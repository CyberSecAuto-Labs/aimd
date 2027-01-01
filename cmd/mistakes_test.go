package cmd_test

import (
	"bytes"
	"context"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/CyberSecAuto-Labs/aimd/cmd"
	"github.com/CyberSecAuto-Labs/aimd/internal/home"
	"github.com/CyberSecAuto-Labs/aimd/internal/testkit"
)

// Commands given in the wrong place, answered late, or stopped by a problem halfway.

// late is somebody who does something else before they answer.
type late struct {
	first func()
	typed io.Reader
}

func (l *late) Read(p []byte) (int, error) {
	if l.first != nil {
		l.first()
		l.first = nil
	}
	return l.typed.Read(p) //nolint:wrapcheck // a test
}

// answerAfter is answer, but something happens while the question is open.
func (u *user) answerAfter(first func(), typed string, args ...string) (string, error) {
	u.t.Helper()
	var out bytes.Buffer
	c := cmd.New(cmd.Env{In: &late{first, strings.NewReader(typed)}, Out: &out, Err: &out, Terminal: true})
	c.SetArgs(args)
	err := c.ExecuteContext(context.Background())
	return out.String(), err //nolint:wrapcheck // compared by tests
}

var nothingHidden = []string{"AGENTS.md", "notes/a", "notes/b", "src/main.go"}

func mustNotWork(t *testing.T, out string, err error, parts ...string) {
	t.Helper()
	if err == nil {
		t.Errorf("it worked:\n%s", out)
		return
	}
	wantText(t, err.Error(), parts...)
}

// Answers about secrets and the hiding of files belong to one private repository.
func TestInitWithAnotherStoreAndRepository(t *testing.T) {
	u := tracking(t)
	other, store := testkit.NewRemote(t), filepath.Join(t.TempDir(), "other")
	out, err := u.run("--store", store, "init", other)
	mustNotWork(t, out, err, u.Remote, "AIMD_HOME")
	if _, err := os.Stat(store); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("a store was made: %v", err)
	}
	if c, err := home.LoadConfig(u.Home); err != nil || c.Remote != u.Remote {
		t.Errorf("config = %+v, %v", c, err)
	}
	u.ok("save")
}

func TestRelativeStore(t *testing.T) {
	w := testkit.NewWorld(t)
	t.Setenv("AIMD_HOME", filepath.Join(t.TempDir(), "new"))
	dir := t.TempDir()
	t.Chdir(dir)
	u := &user{World: w, t: t}
	u.ok("init", w.Remote, "--store", "data")
	entries, err := os.ReadDir(dir)
	if err != nil || len(entries) != 1 {
		t.Errorf("in the folder: %v, %v", entries, err)
	}
	t.Chdir(w.Git.Root)
	w.Git.Write("AGENTS.md", "1")
	wantText(t, u.ok("track", "AGENTS.md", "--store", filepath.Join(dir, "data")), pushed)
}

func TestNothingIsTouchedBeforeTheStoreIsFound(t *testing.T) {
	w := testkit.NewWorld(t)
	dir := t.TempDir()
	t.Setenv("AIMD_HOME", dir)
	file := filepath.Join(t.TempDir(), "file")
	if err := os.WriteFile(file, nil, 0o644); err != nil { //nolint:gosec // that is the point
		t.Fatal(err)
	}
	if err := os.Symlink(file, filepath.Join(dir, "store")); err != nil {
		t.Fatal(err)
	}
	u := &user{World: w, t: t}
	out, err := u.run("save")
	mustNotWork(t, out, err, "aimd init")
	if fi, err := os.Stat(file); err != nil || fi.Mode().Perm() != 0o644 {
		t.Errorf("the file has the mode %v, %v", fi.Mode(), err)
	}
}

// The shell hands over "link/../x" as it is, and the system goes up from where the
// link leads.
func TestUpFromALink(t *testing.T) {
	u := tracking(t)
	u.Git.Write("nested/child/x", "1")
	u.Git.Write("nested/AGENTS.md", "nested 1")
	u.ok("track", "nested/AGENTS.md")
	if err := os.Symlink("nested/child", filepath.Join(u.Git.Root, "alias")); err != nil {
		t.Fatal(err)
	}
	u.Git.Write("nested/AGENTS.md", "nested 2")
	u.Git.Write("AGENTS.md", "agents 2")
	u.ok("restore", "alias/../AGENTS.md")
	if got := u.Git.Read("nested/AGENTS.md") + ", " + u.Git.Read("AGENTS.md"); got != "nested 1, agents 2" {
		t.Errorf("files = %q", got)
	}

	base := t.TempDir()
	testkit.Git(t, base, "init", "-q", "--bare", "-b", "main", "repo.git")
	testkit.Git(t, base, "init", "-q", "--bare", "-b", "main", "else/repo.git")
	if err := os.Mkdir(filepath.Join(base, "else/child"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("else/child", filepath.Join(base, "alias")); err != nil {
		t.Fatal(err)
	}
	t.Setenv("AIMD_HOME", filepath.Join(t.TempDir(), "new"))
	t.Chdir(base)
	wantText(t, u.ok("init", "alias/../repo.git"), filepath.Join("else", "repo.git"))
}

// A variable that is empty in a script must not mean the whole project.
func TestEmptyPath(t *testing.T) {
	u := tracking(t)
	u.Git.Write("AGENTS.md", "2")
	before := everything(t, u.Git.Root, u.Home)
	for _, args := range [][]string{{"restore", ""}, {"untrack", ""}, {"track", ""}, {"log", ""}} {
		out, err := u.run(args...)
		mustNotWork(t, out, err, "empty")
	}
	if d := testkit.Diff(before, everything(t, u.Git.Root, u.Home)); len(d) != 0 {
		t.Errorf("changed:\n%s", strings.Join(d, "\n"))
	}
}

func TestUntrackEverythingAsks(t *testing.T) {
	u := tracking(t)
	out, err := u.run("untrack", ".")
	mustNotWork(t, out, err, "--yes")
	if out, err := u.answer("n\n", "untrack", "."); err != nil || !strings.Contains(out, "Nothing was changed") {
		t.Errorf("untrack = %v\n%s", err, out)
	}
	gitAdds(t, u, "src/main.go")
	u.ok("untrack", ".", "--yes")
	wantLines(t, u.ok("status"), "Nothing is tracked in app yet. Run `aimd track <path>` to start.")
	gitAdds(t, u, nothingHidden...)
}

func TestSaveWarnsAboutFilesInGit(t *testing.T) {
	u := tracking(t)
	u.Git.Write("notes/new", "1")
	testkit.Git(t, u.Git.Root, "add", "-f", "notes/new")
	wantText(t, u.ok("save"), "⚠ notes/new is already in this project's Git")
}

// A failed removal leaves the files in the store, so they stay hidden.
func TestFailedRemove(t *testing.T) {
	u := tracking(t)
	(&testkit.Folder{T: t, Root: u.StoreDir()}).Write(".git/refs/heads/main.lock/x", "")
	out, err := u.run("remove", "--yes")
	mustNotWork(t, out, err)
	gitAdds(t, u, "src/main.go")
}

// What a command did before it failed is not kept quiet.
func TestFailureAfterTheSave(t *testing.T) {
	u := tracking(t)
	(&testkit.Folder{T: t, Root: u.StoreDir()}).Write(".git/index.lock/x", "")
	out, err := u.run("untrack", "notes")
	mustNotWork(t, out, err)
	wantText(t, out, "Git can see", "git status")
	gitAdds(t, u, "notes/a", "notes/b", "src/main.go")
	out, err = u.run("remove", "--yes")
	mustNotWork(t, out, err)
	wantText(t, out, "Git can see", "git status")
}

func TestRemoveInASecondCopy(t *testing.T) {
	u := tracking(t)
	second := filepath.Join(filepath.Dir(u.Git.Root), "second")
	testkit.Git(t, filepath.Dir(second), "init", "-q", second)
	testkit.Git(t, second, "remote", "add", "origin", "https://example.com/me/app.git")
	t.Chdir(second)
	out, err := u.run("remove", "--yes")
	mustNotWork(t, out, err, u.Git.Root, "aimd remove app")
	gitAdds(t, u, "src/main.go")
	u.ok("remove", "app", "--yes")
}

// y without Enter, and then the terminal is closed.
func TestHalfAnAnswerIsNone(t *testing.T) {
	u := tracking(t)
	u.Git.Write("notes/.env", "TOKEN=1")
	if _, err := u.answer("y", "save"); err != nil {
		t.Fatal(err)
	}
	u.WantSaved(u.Git, map[string]string{"AGENTS.md": "agents 1", "notes/a": "a 1", "notes/b": "b 1"})
	head := testkit.Git(t, u.Remote, "rev-parse", "main")
	out, err := u.answer(u.Remote, "reset", "--remote")
	mustNotWork(t, out, err, "nothing was changed")
	if got := testkit.Git(t, u.Remote, "rev-parse", "main"); got != head {
		t.Error("the private repository was changed")
	}
	gitAdds(t, u, "src/main.go")
}

// A yes only counts for the saves that were there when the question was asked.
func TestMoreSavesFromElsewhereDuringTheQuestion(t *testing.T) {
	u := tracking(t)
	u.SaveElsewhere(u.Git, "notes/a", "from the desktop")
	u.Git.Write("notes/a", "2")
	tip := ""
	out, err := u.answerAfter(func() {
		u.SaveElsewhere(u.Git, "notes/a", "from the desktop again")
		tip = testkit.Git(t, u.Remote, "rev-parse", "main")
		if out, err := (&user{World: u.World, t: t}).run("save"); err != nil {
			t.Errorf("save: %v\n%s", err, out)
		}
	}, "y\n", "save")
	mustNotWork(t, out, err, "changed again")
	if got := testkit.Git(t, u.Remote, "rev-parse", "main"); got != tip {
		t.Error("pushed over a save that nobody was told about")
	}
	u.ok("save", "--yes")
	if got := testkit.BranchFiles(t, u.Remote, u.Git.Key); got["notes/a"] != "2" {
		t.Errorf("the remote has %q", got)
	}
}

func TestLastRemovalIsPushedLater(t *testing.T) {
	u := tracking(t)
	away := func(from, to string) {
		t.Helper()
		if err := os.Rename(from, to); err != nil {
			t.Fatal(err)
		}
	}
	away(u.Remote, u.Remote+"-away")
	wantText(t, u.ok("remove", "--yes"), "⚠ Not pushed")
	away(u.Remote+"-away", u.Remote)
	for _, args := range [][]string{{"status", "--all"}, {"status"}, {"doctor", "--all"}, {"doctor"}} {
		wantText(t, u.ok(args...), "1 save is not pushed yet")
	}
	wantText(t, u.ok("save"), pushed)
	if got := testkit.BranchFiles(t, u.Remote, u.Git.Key); len(got) != 0 {
		t.Errorf("the remote still has %q", got)
	}
	if out := u.ok("save", "--all"); strings.Contains(out, pushed) || !strings.Contains(out, "No project is tracked") {
		t.Errorf("printed:\n%s", out)
	}
}

func TestNotEverythingIsSaved(t *testing.T) {
	u := tracking(t)
	u.Git.Write("notes/.env", "TOKEN=1")
	wantLines(t, u.ok("save"),
		"✓ Everything else was saved already",
		"⚠ notes/.env is not saved: it looks like a secret. Run `aimd save` in a terminal to decide")
	if _, err := u.answer("n\n", "save"); err != nil {
		t.Fatal(err)
	}
	wantLines(t, u.ok("save"), "✓ Everything else was saved already", "  1 file is not saved, `aimd status` says why")
	wantLines(t, u.ok("status"),
		"app: AGENTS.md, notes/",
		"  notes/.env is not saved: you chose not to save it",
		"✓ Everything else is saved and pushed")
}

func TestUntrackInsideAFolderThatGitShows(t *testing.T) {
	u := tracking(t)
	u.Git.Write(".gitignore", "!notes/\n!notes/**\n")
	out := u.ok("untrack", "notes/a")
	if strings.Contains(out, "still hidden") {
		t.Errorf("printed:\n%s", out)
	}
	wantText(t, out, "⚠ Git can see it now")
}

func TestRestoreSaysNothingFalse(t *testing.T) {
	u := tracking(t)
	out, err := u.run("restore", "missing")
	mustNotWork(t, out, err)
	if strings.Contains(out, "✓") {
		t.Errorf("printed:\n%s", out)
	}
	u.Git.Write("notes/a", "-----BEGIN PRIVATE KEY-----\nx\n-----END PRIVATE KEY-----\n")
	out = u.ok("restore", "notes/a", "--dry-run")
	wantText(t, out, "⚠ notes/a would not be replaced, because its present content is not saved: it looks like a secret")
	if strings.Contains(out, "Would restore") || strings.Contains(out, "✓ Nothing") {
		t.Errorf("printed:\n%s", out)
	}
	wantText(t, u.ok("restore", "notes/a", "--dry-run", "--yes"), "✓ Would restore notes/a")
}

func TestRestoreWithAnUntrackedFileInside(t *testing.T) {
	u := tracking(t)
	version := strings.Fields(u.ok("log", "notes/a"))[0]
	u.ok("untrack", "notes/a")
	u.Git.Write("notes/a", "own")
	out := u.ok("restore", "notes", "--version", version)
	wantText(t, out, "notes/a differs from the last save and was left alone")
	if strings.Contains(out, "the same") {
		t.Errorf("printed:\n%s", out)
	}
}

func TestUntrackPreviewNamesHeldFiles(t *testing.T) {
	u := tracking(t)
	u.Git.Write("notes/.env", "TOKEN")
	wantText(t, u.ok("untrack", "AGENTS.md", "--dry-run"), "notes/.env is not saved")
}

// --yes answers the questions of the real command, so the preview counts with it.
func TestDryRunWithYes(t *testing.T) {
	u := tracking(t)
	u.Git.Write("notes/.env", "TOKEN=1")
	before := everything(t, u.Home)
	wantText(t, u.ok("save", "--dry-run", "--yes"), "✓ Would save 1 new")
	if d := testkit.Diff(before, everything(t, u.Home)); len(d) != 0 {
		t.Errorf("changed:\n%s", strings.Join(d, "\n"))
	}
	wantText(t, u.ok("save", "--dry-run"), "notes/.env is not saved")
}

func TestResetRemoteOfAnOldStore(t *testing.T) {
	u := tracking(t)
	old := filepath.Join(t.TempDir(), "old")
	testkit.Git(t, filepath.Dir(old), "clone", "-q", u.Remote, old)
	(&testkit.Folder{T: t, Root: old}).Write(".aimd/registry.json", "{}")
	testkit.Git(t, old, "add", ".")
	testkit.Git(t, old, "commit", "-q", "-m", "old")
	testkit.Git(t, old, "push", "-q", "origin", "HEAD:main")
	tip := testkit.Git(t, u.Remote, "rev-parse", "main")
	out, err := u.answer(u.Remote+"\n", "reset", "--remote")
	mustNotWork(t, out, err)
	if got := testkit.Git(t, u.Remote, "rev-parse", "main"); got != tip {
		t.Error("the private repository was emptied")
	}
	gitAdds(t, u, "src/main.go")
}

func TestResetAfterSomethingChanged(t *testing.T) {
	for name, change := range map[string]func(u *user){
		"another project": func(u *user) {
			u.Plain.Write("todo/x", "x 1")
			u.Track(u.Plain, "todo")
		},
		"a save": func(u *user) {
			u.Git.Write("notes/a", "2")
			u.Save(u.Git)
		},
		"a save from elsewhere": func(u *user) { u.SaveElsewhere(u.Git, "notes/a", "from the desktop") },
		"a watcher":             func(u *user) { testkit.HoldWatch(u.t, u.StoreDir()) },
	} {
		t.Run(name, func(t *testing.T) {
			u := tracking(t)
			tip := ""
			out, err := u.answerAfter(func() {
				change(u)
				tip = testkit.Git(t, u.Remote, "rev-parse", "main")
			}, u.Remote+"\n", "reset", "--remote")
			mustNotWork(t, out, err)
			if got := testkit.Git(t, u.Remote, "rev-parse", "main"); got != tip {
				t.Error("the private repository was emptied")
			}
			gitAdds(t, u, "src/main.go")
		})
	}
}

// What watching cannot say with a question, it says once.
func TestWatchWarns(t *testing.T) {
	u := tracking(t)
	out, stop := startWatch(t)
	u.Git.Write("notes/public", "1")
	testkit.Git(t, u.Git.Root, "add", "-f", "notes/public")
	u.Git.Write(".gitignore", "!AGENTS.md\n")
	if err := os.Symlink("a", filepath.Join(u.Git.Root, "notes/link")); err != nil {
		t.Fatal(err)
	}
	says := func(what string) func() bool {
		return func() bool { return strings.Contains(out.String(), what) }
	}
	u.Git.Write("notes/a", "2")
	waitFor(t, "word about the file in Git", out, says("app: notes/public is already in this project's Git"))
	waitFor(t, "word about the visible file", out, says("app: AGENTS.md can be seen by Git"))
	waitFor(t, "word about the link", out, says("app: 1 file not saved"))
	u.Git.Write("notes/a", "3")
	waitFor(t, "another save", out, func() bool { return u.Saved(u.Git)["notes/a"] == "3" })
	if err := stop(); err != nil {
		t.Errorf("watch = %v", err)
	}
	if n := strings.Count(out.String(), "can be seen by Git"); n != 1 {
		t.Errorf("said %d times:\n%s", n, out)
	}
}
