package cmd_test

import (
	"errors"
	"maps"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	"github.com/CyberSecAuto-Labs/aimd/internal/home"
	"github.com/CyberSecAuto-Labs/aimd/internal/testkit"
)

const pushed = "✓ Pushed to your private store"

func TestTrack(t *testing.T) {
	u := newUser(t)
	u.Git.Write("AGENTS.md", "1")
	u.Git.Write("notes/a", "1")
	u.Git.Write("notes/api.md", "public")
	u.Git.Write("notes/.env", "TOKEN=1")
	testkit.Git(t, u.Git.Root, "add", "notes/api.md")
	out, err := u.answer("n\n", "track", "AGENTS.md", "notes/")
	if err != nil {
		t.Fatal(err)
	}
	wantLines(t, out,
		"? notes/.env looks like a secret. Save it to your private store? [y/N] ✓ Tracking AGENTS.md",
		"✓ Tracking notes/ (2 files, new ones included)",
		"⚠ notes/api.md is already in this project's Git, so it can't be hidden",
		pushed)
	u.WantSaved(u.Git, map[string]string{"AGENTS.md": "1", "notes/a": "1", "notes/api.md": "public"})

	u.Git.Write("notes/a", "2")
	wantLines(t, u.ok("track", "AGENTS.md"),
		"✓ AGENTS.md is tracked already",
		"✓ Saved 1 changed",
		"⚠ notes/api.md is already in this project's Git, so it can't be hidden",
		pushed)
	u.Git.Write("notes/a", "3")
	wantLines(t, u.ok("save"), "✓ Saved 1 changed", pushed,
		"⚠ notes/api.md is already in this project's Git, so it can't be hidden")
}

func TestTrackWarnsAboutOtherBranches(t *testing.T) {
	u := newUser(t)
	u.Git.Write("AGENTS.md", "1")
	testkit.Git(t, u.Git.Root, "commit", "-q", "--allow-empty", "-m", "start")
	testkit.Git(t, u.Git.Root, "checkout", "-q", "-b", "other")
	testkit.Git(t, u.Git.Root, "add", "AGENTS.md")
	testkit.Git(t, u.Git.Root, "commit", "-q", "-m", "public")
	testkit.Git(t, u.Git.Root, "checkout", "-q", "main")
	u.Git.Write("AGENTS.md", "1")
	wantText(t, u.ok("track", "AGENTS.md"), "⚠ AGENTS.md is also on the branch other. Switching to it replaces your file without a warning")
}

func TestTrackRefuses(t *testing.T) {
	u := newUser(t)
	for _, args := range [][]string{{"track"}, {"track", "missing"}, {"track", "."}} {
		if out, err := u.run(args...); err == nil {
			t.Errorf("%q worked:\n%s", args, out)
		}
	}
}

func TestSave(t *testing.T) {
	u := tracking(t)
	wantLines(t, u.ok("save"), "✓ Everything was saved already")
	u.Git.Write("AGENTS.md", "2")
	u.Git.Write("notes/a", "2")
	u.Git.Write("notes/c", "1")
	u.Git.Remove("notes/b")
	t.Chdir("notes") // any folder of the project will do
	wantLines(t, u.ok("save"), "✓ Saved 2 changed, 1 new, 1 deleted", pushed)
	u.WantSaved(u.Git, map[string]string{"AGENTS.md": "2", "notes/a": "2", "notes/c": "1"})
}

func TestSaveAll(t *testing.T) {
	u := tracking(t)
	u.Plain.Write("todo/x", "x 1")
	u.Track(u.Plain, "todo")
	u.Git.Write("AGENTS.md", "2")
	u.Plain.Write("todo/x", "x 2")
	wantLines(t, u.ok("save", "--all"), "app", "✓ Saved 1 changed", pushed, "", "plain", "✓ Saved 1 changed", pushed)

	if err := os.Rename(u.Git.Root, u.Git.Root+"-away"); err != nil {
		t.Fatal(err)
	}
	u.Plain.Write("todo/x", "x 3")
	t.Chdir(u.Plain.Root)
	out, err := u.run("save", "--all")
	if err == nil {
		t.Error("a project that cannot be saved must be an error")
	}
	wantText(t, out, "relocate", "✓ Saved 1 changed")
	u.WantSaved(u.Plain, map[string]string{"todo/x": "x 3"})
}

func TestSaveOffline(t *testing.T) {
	u := tracking(t)
	if err := os.Rename(u.Remote, u.Remote+"-away"); err != nil {
		t.Fatal(err)
	}
	u.Git.Write("AGENTS.md", "2")
	out := u.ok("save")
	wantText(t, out, "✓ Saved 1 changed\n⚠ Not pushed, the next save tries again: ")
	if strings.Contains(out, "?") { // what becomes of a line break
		t.Errorf("printed:\n%s", out)
	}
	wantText(t, u.ok("status"), "1 save is not pushed yet")
}

func TestBeforeInit(t *testing.T) {
	w := testkit.NewWorld(t)
	t.Setenv("AIMD_HOME", filepath.Join(t.TempDir(), "new"))
	t.Chdir(w.Git.Root)
	u := &user{World: w, t: t}
	for _, args := range [][]string{{"save"}, {"restore"}, {"status"}, {"log"}, {"doctor"}, {"track", "x"}, {"untrack", "x"}, {"watch"}, {"remove"}, {"reset"}, {"relocate"}} {
		if _, err := u.run(args...); err == nil || !strings.Contains(err.Error(), "run `aimd init <url>`") {
			t.Errorf("%s: %v", args[0], err)
		}
	}
}

func TestNothingTracked(t *testing.T) {
	u := newUser(t)
	for _, name := range []string{"save", "restore", "status", "log"} {
		wantLines(t, u.ok(name), "Nothing is tracked in app yet. Run `aimd track <path>` to start.")
	}
}

func TestNoTerminalHoldsBack(t *testing.T) {
	u := tracking(t)
	u.Git.Write("notes/.env", "TOKEN=1")
	u.Git.Write("notes/a", "2")
	wantLines(t, u.ok("save"),
		"✓ Saved 1 changed",
		pushed,
		"⚠ notes/.env is not saved: it looks like a secret. Run `aimd save` in a terminal to decide")
	u.WantSaved(u.Git, map[string]string{"AGENTS.md": "agents 1", "notes/a": "2", "notes/b": "b 1"})
	wantText(t, u.ok("status"), "notes/.env is not saved: it looks like a secret")
}

func TestSecretAnswers(t *testing.T) {
	u := tracking(t)
	u.Git.Write("notes/.env", "TOKEN=1")
	if out, err := u.answer("", "save"); err != nil { // Ctrl-D is no answer
		t.Fatal(err)
	} else {
		wantText(t, out, "notes/.env is not saved")
	}
	if _, err := u.answer("no\n", "save"); err != nil {
		t.Fatal(err)
	}
	out, err := u.answer("", "save")
	if err != nil || strings.Contains(out, "?") {
		t.Errorf("asked again: %s, %v", out, err)
	}
	wantText(t, u.ok("status"), "notes/.env is not saved: you chose not to save it")

	u.Git.Write("notes/.env.local", "TOKEN=2")
	wantLines(t, u.ok("save", "--yes"), "✓ Saved 1 new", pushed)
	if err := os.Symlink("a", filepath.Join(u.Git.Root, "notes/link")); err != nil {
		t.Fatal(err)
	}
	wantLines(t, u.ok("save"), "✓ Everything else was saved already", "  2 files are not saved, `aimd status` says why")
}

func TestDeletionsAsk(t *testing.T) {
	u := tracking(t)
	u.Git.Remove("notes/a", "AGENTS.md")
	wantText(t, u.ok("save"), "⚠ 2 files are gone, but not recorded as deleted: AGENTS.md, notes/a. Run `aimd save` in a terminal to decide")
	out, err := u.answer("y\n", "save")
	if err != nil {
		t.Fatal(err)
	}
	wantLines(t, out,
		"  AGENTS.md",
		"  notes/a",
		"? These 2 files are gone. Record them as deleted? Their saved versions stay in history [y/N] ✓ Saved 2 deleted",
		pushed)
	u.WantSaved(u.Git, map[string]string{"notes/b": "b 1"})
}

func TestSavesFromElsewhereAsk(t *testing.T) {
	u := tracking(t)
	u.SaveElsewhere(u.Git, "notes/a", "from the desktop")
	u.Git.Write("notes/a", "2")
	remote := func() string { return testkit.Git(t, u.Remote, "rev-parse", "main") }
	before := remote()

	for _, typed := range []string{"", "n\n"} { // no terminal, and "no"
		out, err := u.exec(typed, typed != "", "save")
		if err != nil {
			t.Fatal(err)
		}
		wantText(t, out, "⚠ Not pushed: your private store has saves this machine doesn't know, in: app")
		if typed != "" {
			wantText(t, out, "? Continue with this machine's files? The other versions stay in history [y/N]")
		}
		u.WantSaved(u.Git, map[string]string{"AGENTS.md": "agents 1", "notes/a": "2", "notes/b": "b 1"})
		if remote() != before {
			t.Error("pushed")
		}
	}
	wantText(t, u.ok("status"), "saves this machine doesn't know")
	u.Git.Write("notes/b", "2")
	wantText(t, u.ok("track", "notes"), "Run `aimd save` to decide")

	out, err := u.exec("", false, "save", "--yes")
	if err != nil {
		t.Fatal(err)
	}
	wantText(t, out, pushed)
	if remote() == before {
		t.Error("not pushed")
	}
	if got := testkit.BranchFiles(t, u.Remote, u.Git.Key); !maps.Equal(got, map[string]string{"AGENTS.md": "agents 1", "notes/a": "2", "notes/b": "2"}) {
		t.Errorf("the remote has %q", got)
	}
	if got := testkit.Git(t, u.Remote, "log", "-p", "main"); !strings.Contains(got, "+from the desktop") {
		t.Errorf("the other version is gone:\n%s", got)
	}
	if log := u.ok("log", "notes/a"); strings.Count(log, "\n") != 3 {
		t.Errorf("want three versions:\n%s", log)
	}
}

var hourAgo = regexp.MustCompile(`(?m)^[0-9a-f]{7}`)

func TestLogAndRestoreVersion(t *testing.T) {
	u := tracking(t)
	u.Git.Write("notes/a", "a 2")
	u.ok("save")
	log := u.ok("log", "notes/a")
	ids := hourAgo.FindAllString(log, -1)
	if len(ids) != 2 {
		t.Fatalf("log:\n%s", log)
	}
	wantLines(t, log, ids[0]+"  just now      changed", ids[1]+"  just now      added")
	wantLines(t, u.ok("log"), ids[0]+"  just now      changed notes/a", ids[1]+"  just now      added AGENTS.md, notes/a, notes/b")
	wantText(t, u.ok("log", "--all", "--limit", "1"), "app\n"+ids[0])
	wantText(t, u.ok("log", "-v"), "laptop")
	if got := strings.Count(u.ok("log", "--limit", "1"), "\n"); got != 1 {
		t.Errorf("--limit 1 printed %d lines", got)
	}

	u.Git.Write("notes/a", "a 3")
	out := u.ok("restore", "notes/a", "--version", ids[1])
	if m := regexp.MustCompile(`^✓ Saved your current version first \([0-9a-f]{7}\)\n✓ Restored notes/a from just now\n` + pushed + `\n$`); !m.MatchString(out) {
		t.Errorf("printed:\n%s", out)
	}
	if got := u.Git.Read("notes/a"); got != "a 1" {
		t.Errorf("notes/a = %q", got)
	}
	if _, err := u.run("log", "nothing/here"); err != nil {
		t.Errorf("log of an unknown path: %v", err)
	}
}

func TestRestore(t *testing.T) {
	u := tracking(t)
	wantLines(t, u.ok("restore"), "✓ Nothing is missing")
	u.Git.Remove("notes/b")
	u.Git.Write("AGENTS.md", "2")
	wantLines(t, u.ok("restore"),
		"✓ Restored notes/b from just now",
		"⚠ AGENTS.md differs from the last save and was left alone. `aimd restore <path>` replaces it")

	u.Git.Write("notes/new", "1")
	t.Chdir("notes")
	wantText(t, u.ok("restore", "."), "  notes/new is newer than that version and stays")
	wantText(t, u.ok("restore", "../AGENTS.md"), "✓ Restored AGENTS.md")
	if _, err := u.run("restore", "missing"); err == nil {
		t.Error("restore of an unknown path worked")
	}
	if _, err := u.run("restore", "--version", "1234567"); err == nil {
		t.Error("restore of a version without a path worked")
	}
}

func TestRestoreThatCannotReplaceIsAnError(t *testing.T) {
	u := tracking(t)
	u.ok("untrack", "notes/b") // so that a public file can be there
	u.Git.Write("notes/a", "-----BEGIN PRIVATE KEY-----\nx\n-----END PRIVATE KEY-----\n")
	out, err := u.run("restore", "notes/a")
	if err == nil {
		t.Error("no error")
	}
	wantText(t, out, "⚠ notes/a was not replaced, because its present content is not saved: it looks like a secret")
}

func TestUntrack(t *testing.T) {
	u := tracking(t)
	wantLines(t, u.ok("untrack", "notes/a"),
		"✓ Stopped saving notes/a. The file stays here, and its saved versions stay in history",
		"  It is still hidden from Git, because it is inside a tracked folder",
		pushed)
	wantLines(t, u.ok("untrack", "notes"),
		"✓ Stopped saving notes. The files stay here, and their saved versions stay in history",
		"⚠ Git can see them now. Check `git status` before `git add .`",
		pushed)
	gitAdds(t, u, "notes/a", "notes/b", "src/main.go")
	if _, err := u.run("untrack", "src"); err == nil {
		t.Error("untrack of something that is not tracked worked")
	}
}

func TestRelocate(t *testing.T) {
	u := tracking(t)
	moved := u.Git.Root + "-moved"
	if err := os.Rename(u.Git.Root, moved); err != nil {
		t.Fatal(err)
	}
	t.Chdir(moved)
	if _, err := u.run("save"); err == nil || !strings.Contains(err.Error(), "aimd relocate") {
		t.Errorf("save = %v, want the way out", err)
	}
	wantLines(t, u.ok("relocate"), "✓ app is at "+moved+" now", "  Run `aimd restore` to put back files that are missing")
	wantLines(t, u.ok("save"), "✓ Everything was saved already")
}

func TestRelocateByName(t *testing.T) {
	u := newUser(t)
	if _, err := u.run("relocate"); err == nil || !strings.Contains(err.Error(), "aimd track <path>") {
		t.Errorf("relocate with an empty store = %v", err)
	}
	u.Plain.Write("todo/x", "1")
	u.Track(u.Plain, "todo")
	moved := u.Plain.Root + "-moved"
	if err := os.Rename(u.Plain.Root, moved); err != nil {
		t.Fatal(err)
	}
	t.Chdir(moved)
	if _, err := u.run("relocate"); err == nil || !strings.Contains(err.Error(), "aimd relocate <project>") {
		t.Errorf("relocate = %v, want the names of the projects", err)
	}
	if _, err := u.run("relocate", "nobody"); err == nil {
		t.Error("an unknown project worked")
	}
	u.ok("relocate", "plain")
	u.ok("save")
}

// A renamed repository has another address, so for aimd it is another project.
func TestRemoteAddressChanged(t *testing.T) {
	u := tracking(t)
	testkit.Git(t, u.Git.Root, "remote", "set-url", "origin", "https://example.com/me/renamed.git")
	if _, err := u.run("save"); err == nil || !strings.Contains(err.Error(), "aimd relocate") {
		t.Errorf("save = %v, want the way out", err)
	}
	if _, err := u.run("relocate", "app"); err == nil || !strings.Contains(err.Error(), "`aimd remove app`, then `aimd track <path>`") {
		t.Fatalf("relocate = %v, want the way out", err)
	}
	u.ok("remove", "app", "--yes")
	u.ok("track", "AGENTS.md", "notes")
	wantLines(t, u.ok("save"), "✓ Everything was saved already")
	if got := testkit.Git(t, u.Git.Root, "status", "--porcelain", "AGENTS.md", "notes"); got != "" {
		t.Errorf("Git sees %q", got)
	}
}

func TestStatus(t *testing.T) {
	u := tracking(t)
	wantLines(t, u.ok("status"), "app: AGENTS.md, notes/", "✓ Everything is saved and pushed")
	u.Git.Write("AGENTS.md", "2")
	u.Git.Write("notes/new", "1")
	u.Git.Remove("notes/b")
	if err := os.Symlink("a", filepath.Join(u.Git.Root, "notes/link")); err != nil {
		t.Fatal(err)
	}
	wantLines(t, u.ok("status"),
		"app: AGENTS.md, notes/",
		"✎ AGENTS.md changed",
		"✎ notes/new is new",
		"✎ notes/b is deleted",
		"  notes/link is not saved: it is a symlink")
	u.Plain.Write("todo/x", "1")
	u.Track(u.Plain, "todo")
	wantLines(t, u.ok("status", "--all"),
		"✎ app: 1 changed, 1 new, 1 deleted, 1 not saved",
		"✓ plain")
	wantText(t, u.ok("status", "--all", "-v"), "✎ AGENTS.md changed", "plain: todo/")
	if err := os.Rename(u.Plain.Root, u.Plain.Root+"-away"); err != nil {
		t.Fatal(err)
	}
	wantText(t, u.ok("status", "--all"), "✗ plain: ")
}

func TestDoctor(t *testing.T) {
	u := tracking(t)
	out := u.ok("doctor")
	wantText(t, out, "✓ your private repository can be reached", u.Remote, "✓ no problem found")

	u.Git.Write(".gitignore", "!AGENTS.md\n")
	u.Git.Write(".ignore", "*.log\n")
	out, err := u.run("doctor")
	if err == nil {
		t.Error("a file that git can see must be an error")
	}
	wantText(t, out, "✗ AGENTS.md can be seen by Git", "⚠ ", ".ignore")
}

func TestDoctorFindsOldLinks(t *testing.T) {
	u := tracking(t)
	if err := os.Symlink("/gone/store/repos/"+u.Git.Key+"/CLAUDE.md", filepath.Join(u.Git.Root, "CLAUDE.md")); err != nil {
		t.Fatal(err)
	}
	out, err := u.run("doctor")
	if err == nil {
		t.Error("no error")
	}
	wantText(t, out, "✗ CLAUDE.md is a link into the store of an old aimd")
}

func TestDoctorOffline(t *testing.T) {
	u := tracking(t)
	if err := os.Rename(u.Remote, u.Remote+"-away"); err != nil {
		t.Fatal(err)
	}
	wantText(t, u.ok("doctor"), "⚠ your private repository cannot be reached")
}

func TestRemove(t *testing.T) {
	u := tracking(t)
	if _, err := u.run("remove"); err == nil || !strings.Contains(err.Error(), "--yes") {
		t.Errorf("remove without a terminal = %v, want a hint at --yes", err)
	}
	if out, err := u.answer("n\n", "remove"); err != nil {
		t.Error(err)
	} else {
		wantText(t, out, "Nothing was changed")
	}
	u.WantSaved(u.Git, map[string]string{"AGENTS.md": "agents 1", "notes/a": "a 1", "notes/b": "b 1"})
	out, err := u.answer("y\n", "remove")
	if err != nil {
		t.Fatal(err)
	}
	wantLines(t, out,
		"? Stop saving app and take it out of your private store? Its files stay here, and saved versions stay in history [y/N] ✓ Removed app",
		"⚠ Git can see its files now. Check `git status` before `git add .`",
		pushed)
	u.WantSaved(u.Git, map[string]string{})
	gitAdds(t, u, "AGENTS.md", "notes/a", "notes/b", "src/main.go")
	if _, err := u.run("remove", "app", "--yes"); err == nil {
		t.Error("removing it twice worked")
	}
}

func TestReset(t *testing.T) {
	u := tracking(t)
	if _, err := u.run("reset"); err == nil {
		t.Error("reset without an answer worked")
	}
	out := u.ok("reset", "--yes")
	wantLines(t, out,
		"  app at "+u.Git.Root,
		"✓ Forgot 1 project on this machine. All files stay where they are",
		"⚠ Git can see them now. Check `git status` before `git add .`")
	gitAdds(t, u, "AGENTS.md", "notes/a", "notes/b", "src/main.go")
	u.WantSaved(u.Git, map[string]string{"AGENTS.md": "agents 1", "notes/a": "a 1", "notes/b": "b 1"})
	wantLines(t, u.ok("reset", "--yes"), "No project is recorded on this machine, so there is nothing to forget")
}

func TestResetRemoteStillNeedsTypedURL(t *testing.T) {
	u := tracking(t)
	saves := func() string { return strings.TrimSpace(testkit.Git(t, u.Remote, "rev-list", "--count", "main")) }
	before := everything(t, u.Git.Root, u.Remote, filepath.Join(u.Home, "config"))
	tip := testkit.Git(t, u.StoreDir(), "rev-parse", "main")
	for _, typed := range []string{"", "\n", "y\n", u.Remote + "x\n"} {
		if out, err := u.answer(typed, "reset", "--remote", "--yes"); err == nil {
			t.Errorf("--yes and %q were enough:\n%s", typed, out)
		}
	}
	if d := testkit.Diff(before, everything(t, u.Git.Root, u.Remote, filepath.Join(u.Home, "config"))); len(d) != 0 {
		t.Errorf("changed:\n%s", strings.Join(d, "\n"))
	}
	if testkit.Git(t, u.StoreDir(), "rev-parse", "main") != tip {
		t.Error("the store was changed")
	}
	gitAdds(t, u, "src/main.go")
	out, err := u.answer(u.Remote+"\n", "reset", "--remote")
	if err != nil {
		t.Fatal(err)
	}
	wantText(t, out, u.Remote, "✓ Emptied your private repository")
	if saves() != "1" {
		t.Errorf("%s saves are left", saves())
	}
	u.ok("track", "notes") // the store works again
}

func TestResetWhileWatching(t *testing.T) {
	u := tracking(t)
	testkit.HoldWatch(t, u.StoreDir())
	if _, err := u.run("reset", "--yes"); err == nil || !strings.Contains(err.Error(), "aimd watch") {
		t.Errorf("reset = %v", err)
	}
}

func TestRemovedCommands(t *testing.T) {
	u := newUser(t)
	if _, err := u.run("sync", "--all"); err == nil || !strings.Contains(err.Error(), "aimd save") {
		t.Errorf("sync = %v", err)
	}
	if _, err := u.run("resolve"); err == nil || !strings.Contains(err.Error(), "unknown command") {
		t.Errorf("resolve = %v", err)
	}
	if help := u.ok("--help"); strings.Contains(help, "sync ") || strings.Contains(help, "ymlink") {
		t.Errorf("help still has it:\n%s", help)
	}
}

func TestDryRunChangesNothing(t *testing.T) {
	u := tracking(t)
	u.Git.Write("AGENTS.md", "2")
	u.Git.Write("notes/.env", "TOKEN=1")
	u.Git.Write("more/x", "1")
	if err := os.Chmod(u.Home, 0o755); err != nil {
		t.Fatal(err)
	}
	before := everything(t, u.Git.Root, u.Home, u.Remote)
	for want, args := range map[string][]string{
		"Would track more/ (1 file, new ones included)": {"track", "more"},
		"Would save 1 changed":                          {"save"},
		"Would save 1 changed ":                         {"save", "--all", "--yes"},
		"Would stop saving notes":                       {"untrack", "notes"},
		"Would restore AGENTS.md":                       {"restore", "AGENTS.md"},
		"Would remove app":                              {"remove"},
		"Would forget 1 project":                        {"reset"},
		"Would empty your private repository":           {"reset", "--remote"},
		"would be at":                                   {"relocate"},
		"Would set up":                                  {"init", u.Remote},
	} {
		out := u.ok(append(args, "--dry-run")...)
		wantText(t, out, strings.TrimSpace(want))
		if strings.Contains(out, "?") || strings.Contains(out, "Pushed") {
			t.Errorf("%q:\n%s", args, out)
		}
		if d := testkit.Diff(before, everything(t, u.Git.Root, u.Home, u.Remote)); len(d) != 0 {
			t.Fatalf("%q changed:\n%s", args, strings.Join(d, "\n"))
		}
	}
	if _, err := u.run("watch", "--dry-run"); err == nil {
		t.Error("watch has no dry run")
	}
}

func TestInit(t *testing.T) {
	w := testkit.NewWorld(t)
	dir := filepath.Join(t.TempDir(), "new")
	t.Setenv("AIMD_HOME", dir)
	t.Chdir(filepath.Dir(w.Remote))
	u := &user{World: w, t: t}
	out := u.ok("init", "remote.git", "--machine", "desk") // relative: must also work from elsewhere
	wantLines(t, out,
		"✓ aimd is set up",
		"  private repository: "+w.Remote,
		"  this machine: desk",
		"  Next: go to a project and run `aimd track <path>`")
	for _, d := range []string{dir, filepath.Join(dir, "store")} {
		if fi, err := os.Stat(d); err != nil || fi.Mode().Perm() != 0o700 {
			t.Errorf("%s: %v, %v", d, fi.Mode(), err)
		}
	}
	t.Chdir(w.Git.Root)
	w.Git.Write("AGENTS.md", "1")
	wantText(t, u.ok("track", "AGENTS.md"), pushed)
	if got := testkit.Git(t, w.Remote, "log", "-1", "--format=%B", "main"); !strings.Contains(got, "Aimd-Machine: desk") {
		t.Errorf("the save does not name the machine:\n%s", got)
	}

	wantLines(t, u.ok("init", w.Remote), "✓ aimd is already set up with "+w.Remote)
	c, err := home.LoadConfig(dir)
	if err != nil || c.MachineName != "desk" {
		t.Errorf("config = %+v, %v", c, err)
	}
	other := testkit.NewRemote(t)
	if _, err := u.run("init", other); err == nil || !strings.Contains(err.Error(), w.Remote) {
		t.Errorf("init with another address = %v", err)
	}
	if c, err = home.LoadConfig(dir); err != nil || c.Remote != w.Remote {
		t.Errorf("config = %+v, %v", c, err)
	}

	// Another machine finds the projects.
	t.Setenv("AIMD_HOME", filepath.Join(t.TempDir(), "second"))
	out, err = u.answer(w.Remote+"\n", "init")
	if err != nil {
		t.Fatal(err)
	}
	wantText(t, out, "Next: go to each project and run `aimd relocate <project>`, then `aimd restore`: app")
	if _, err := u.answer("\n", "init"); err == nil {
		t.Error("an empty address worked")
	}
}

func TestInitRefusesAnOldStore(t *testing.T) {
	w := testkit.NewWorld(t)
	old := filepath.Join(t.TempDir(), "old")
	testkit.Git(t, filepath.Dir(old), "clone", "-q", w.Remote, old)
	(&testkit.Folder{T: t, Root: old}).Write(".aimd/registry.json", "{}")
	testkit.Git(t, old, "add", ".")
	testkit.Git(t, old, "commit", "-q", "-m", "old")
	testkit.Git(t, old, "push", "-q", "origin", "HEAD:main")
	dir := filepath.Join(t.TempDir(), "new")
	t.Setenv("AIMD_HOME", dir)
	u := &user{World: w, t: t}
	if _, err := u.run("init", w.Remote); err == nil || !strings.Contains(err.Error(), "start fresh") {
		t.Errorf("init = %v", err)
	}
	if _, err := home.LoadConfig(dir); !errors.Is(err, home.ErrNoConfig) {
		t.Errorf("a config was written: %v", err)
	}
}
