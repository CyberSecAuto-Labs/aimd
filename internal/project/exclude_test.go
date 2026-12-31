package project_test

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/CyberSecAuto-Labs/aimd/internal/project"
)

func git(t *testing.T, args ...string) string {
	t.Helper()
	out, err := exec.Command("git", args...).CombinedOutput()
	if err != nil {
		t.Fatalf("git %v: %v\n%s", args, err, out)
	}
	return strings.TrimSpace(string(out))
}

func TestExcludePath(t *testing.T) {
	base := t.TempDir()
	repo := filepath.Join(base, "repo")
	git(t, "init", repo)
	git(t, "-C", repo, "-c", "user.name=x", "-c", "user.email=x@example.com", "commit", "--allow-empty", "-m", "c")
	worktree := filepath.Join(base, "wt")
	git(t, "-C", repo, "worktree", "add", worktree)

	want, err := os.Stat(filepath.Join(repo, ".git", "info"))
	if err != nil {
		t.Fatal(err)
	}
	for _, root := range []string{repo, worktree} {
		path, err := project.ExcludePath(root)
		if err != nil {
			t.Fatal(err)
		}
		got, err := os.Stat(filepath.Dir(path))
		if err != nil {
			t.Fatal(err)
		}
		if filepath.Base(path) != "exclude" || !os.SameFile(got, want) {
			t.Errorf("ExcludePath(%s) = %s", root, path)
		}
	}
	if _, err := project.ExcludePath(base); err == nil {
		t.Error("want an error outside a repository")
	}
}
