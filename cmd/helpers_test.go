package cmd_test

import (
	"bytes"
	"context"
	"crypto/sha256"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/CyberSecAuto-Labs/aimd/cmd"
	"github.com/CyberSecAuto-Labs/aimd/internal/home"
	"github.com/CyberSecAuto-Labs/aimd/internal/testkit"
)

// user is somebody typing commands on the machine of a World.
type user struct {
	*testkit.World
	t *testing.T

	program string // the installed aimd, may be empty
}

// newUser returns a user who has run init and is in the Git project, in which nothing
// is tracked yet.
func newUser(t *testing.T) *user {
	t.Helper()
	w := testkit.NewWorld(t)
	t.Setenv("AIMD_HOME", w.Home)
	if err := (&home.Config{Remote: w.Remote, MachineName: "laptop"}).Save(w.Home); err != nil {
		t.Fatal(err)
	}
	t.Chdir(w.Git.Root)
	return &user{World: w, t: t}
}

// tracking is newUser with some files tracked.
func tracking(t *testing.T) *user {
	t.Helper()
	u := newUser(t)
	u.Git.Write("AGENTS.md", "agents 1")
	u.Git.Write("notes/a", "a 1")
	u.Git.Write("notes/b", "b 1")
	u.Git.Write("src/main.go", "package main")
	u.Track(u.Git, "AGENTS.md", "notes")
	return u
}

// run runs a command without a terminal and returns everything it printed.
func (u *user) run(args ...string) (string, error) {
	u.t.Helper()
	return u.exec("", false, args...)
}

// answer runs a command in a terminal, with the user typing the given lines.
func (u *user) answer(typed string, args ...string) (string, error) {
	u.t.Helper()
	return u.exec(typed, true, args...)
}

func (u *user) exec(typed string, terminal bool, args ...string) (string, error) {
	u.t.Helper()
	var out bytes.Buffer
	c := cmd.New(cmd.Env{In: strings.NewReader(typed), Out: &out, Err: &out, Terminal: terminal, Program: u.program})
	c.SetArgs(args)
	err := c.ExecuteContext(context.Background())
	return out.String(), err //nolint:wrapcheck // compared by tests
}

// ok runs a command that must work.
func (u *user) ok(args ...string) string {
	u.t.Helper()
	out, err := u.run(args...)
	if err != nil {
		u.t.Fatalf("aimd %s: %v\n%s", strings.Join(args, " "), err, out)
	}
	return out
}

func wantLines(t *testing.T, got string, want ...string) {
	t.Helper()
	if want := strings.Join(want, "\n") + "\n"; got != want {
		t.Errorf("printed:\n%s\nwant:\n%s", got, want)
	}
}

func wantText(t *testing.T, got string, parts ...string) {
	t.Helper()
	for _, p := range parts {
		if !strings.Contains(got, p) {
			t.Errorf("%q is missing in:\n%s", p, got)
		}
	}
}

// everything describes all files below the folders, with their times and contents.
func everything(t *testing.T, dirs ...string) map[string]string {
	t.Helper()
	found := map[string]string{}
	for _, dir := range dirs {
		err := filepath.WalkDir(dir, func(p string, _ fs.DirEntry, err error) error {
			if err != nil {
				return err
			}
			fi, err := os.Lstat(p)
			if err != nil {
				return err //nolint:wrapcheck // a test
			}
			what := ""
			switch {
			case fi.Mode().IsRegular():
				b, err := os.ReadFile(p) //nolint:gosec // a test
				if err != nil {
					return err //nolint:wrapcheck // a test
				}
				what = fmt.Sprintf("%x", sha256.Sum256(b))
			case fi.Mode()&fs.ModeSymlink != 0:
				if what, err = os.Readlink(p); err != nil {
					return err //nolint:wrapcheck // a test
				}
			}
			found[p] = fmt.Sprint(fi.Mode(), fi.Size(), fi.ModTime().UnixNano(), what)
			return nil
		})
		if err != nil {
			t.Fatal(err)
		}
	}
	return found
}

func gitAdds(t *testing.T, u *user, want ...string) {
	t.Helper()
	if got := testkit.WouldAdd(t, u.Git.Root); strings.Join(got, "\n") != strings.Join(want, "\n") {
		t.Errorf("git add -A would stage %q, want %q", got, want)
	}
}
