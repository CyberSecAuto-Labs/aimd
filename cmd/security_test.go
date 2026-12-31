package cmd_test

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/CyberSecAuto-Labs/aimd/internal/testkit"
)

// Git exports GIT_DIR to hooks in linked worktrees, and it beats `git -C`.
func TestInheritedGitDirNeverRedirectsCommands(t *testing.T) {
	u := newUser(t)
	u.Git.Write("NOTES.md", "1")
	u.Git.Write("README", "r")
	testkit.Git(t, u.Git.Root, "add", "README")
	testkit.Git(t, u.Git.Root, "commit", "-q", "-m", "c")
	refs := func() string { return testkit.Git(t, u.Git.Root, "for-each-ref") }
	before := refs()
	vars := map[string]string{"GIT_DIR": ".git", "GIT_WORK_TREE": "", "GIT_INDEX_FILE": ".git/index"}
	for k, v := range vars {
		t.Setenv(k, filepath.Join(u.Git.Root, v))
	}
	u.ok("track", "NOTES.md")
	u.Git.Write("NOTES.md", "2")
	u.ok("save")
	u.ok("restore", "NOTES.md")
	u.ok("untrack", "NOTES.md")
	u.ok("track", "NOTES.md")
	u.ok("reset", "--yes")
	t.Setenv("AIMD_HOME", filepath.Join(t.TempDir(), "second"))
	u.ok("init", u.Remote)
	for k := range vars {
		if err := os.Unsetenv(k); err != nil {
			t.Fatal(err)
		}
	}
	if got := refs(); got != before {
		t.Errorf("the project's branches moved:\n%s\nwant:\n%s", got, before)
	}
	if got := testkit.Git(t, u.Git.Root, "ls-files"); got != "README\n" {
		t.Errorf("the project's index changed: %q", got)
	}
}

func TestCredentialsStayOutOfStoreAndOutput(t *testing.T) {
	const token = "ghp_sup3rs3cret"
	u := newUser(t)
	testkit.Git(t, u.Git.Root, "remote", "set-url", "origin", "https://user:"+token+"@example.com/me/app.git")
	u.Git.Write("AGENTS.md", "1")
	out := u.ok("track", "AGENTS.md") + u.ok("status") + u.ok("doctor") + u.ok("log")
	if strings.Contains(out, token) {
		t.Errorf("printed:\n%s", out)
	}
	if strings.Contains(testkit.Git(t, u.StoreDir(), "log", "-p", "--all"), token) {
		t.Error("in the store")
	}
	u.WantSaved(u.Git, map[string]string{"AGENTS.md": "1"})
}

func TestStoreAddressCredentialsAreNotPrinted(t *testing.T) {
	const token = "ghp_sup3rs3cret"
	u := newUser(t)
	t.Setenv("AIMD_HOME", filepath.Join(t.TempDir(), "new"))
	// Port 1 refuses connections.
	out, err := u.run("init", "https://user:"+token+"@127.0.0.1:1/s.git")
	if err == nil {
		t.Fatal("init worked")
	}
	if strings.Contains(out+err.Error(), token) {
		t.Errorf("printed: %s%v", out, err)
	}
}

func TestOldFolderPermissionsAreRepaired(t *testing.T) {
	u := tracking(t)
	for _, d := range []string{u.Home, u.StoreDir()} {
		if err := os.Chmod(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	u.ok("save")
	for _, d := range []string{u.Home, u.StoreDir()} {
		if fi, err := os.Stat(d); err != nil || fi.Mode().Perm() != 0o700 {
			t.Errorf("%s: %v, %v", d, fi.Mode(), err)
		}
	}
}

func TestOddFileNames(t *testing.T) {
	u := newUser(t)
	names := []string{"#n.md", "!n.md", "x[1].md", "a*b.md", `back\slash.md`, "trail ", "q?.md"}
	for _, n := range names {
		u.Git.Write(n, "x")
	}
	u.ok(append([]string{"track", "--"}, names...)...)
	gitAdds(t, u)
	u.Git.Remove(names...)
	u.ok("restore")
	gitAdds(t, u)
	for _, n := range names {
		if u.Git.Read(n) != "x" {
			t.Errorf("%q is not back", n)
		}
	}
	u.Git.Write("a\nb.md", "x")
	if _, err := u.run("track", "a\nb.md"); err == nil {
		t.Error("a name with a line break worked")
	}
}

func TestNamesCannotForgeOutput(t *testing.T) {
	u := tracking(t)
	u.Git.Write("notes/x\x1b[2J", "1")
	u.Git.Write("notes/y\n✓ forged", "1")
	out := u.ok("save") + u.ok("status") + u.ok("log")
	if strings.Contains(out, "\n✓ forged") || strings.Contains(out, "\x1b[2J") {
		t.Errorf("printed: %q", out)
	}
}

func TestLinkedWorktreeIsASecondCopy(t *testing.T) {
	u := tracking(t)
	testkit.Git(t, u.Git.Root, "commit", "-q", "--allow-empty", "-m", "c")
	other := filepath.Join(filepath.Dir(u.Git.Root), "tree")
	testkit.Git(t, u.Git.Root, "worktree", "add", "-q", other)
	(&testkit.Folder{T: t, Root: other}).Write("AGENTS.md", "in the worktree")
	t.Chdir(other)
	if _, err := u.run("track", "AGENTS.md"); err == nil || !strings.Contains(err.Error(), u.Git.Root) {
		t.Errorf("track in a worktree = %v, want the folder that is tracked", err)
	}
}
