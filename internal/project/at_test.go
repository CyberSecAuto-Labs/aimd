package project

import (
	"errors"
	"os"
	"path/filepath"
	"testing"

	"github.com/CyberSecAuto-Labs/aimd/internal/gitcmd"
)

func TestAt(t *testing.T) {
	base, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	repo := filepath.Join(base, "repo")
	if err := os.MkdirAll(filepath.Join(repo, "sub"), 0o755); err != nil {
		t.Fatal(err)
	}
	if _, err := At(repo); !errors.Is(err, ErrNotRepository) {
		t.Errorf("At outside a repository = %v", err)
	}
	run(t, "init", "-q", repo)
	run(t, "-C", repo, "-c", "user.name=t", "-c", "user.email=t@example.com", "commit", "-q", "--allow-empty", "-m", "x")
	tree := filepath.Join(base, "tree")
	run(t, "-C", repo, "worktree", "add", "-q", tree)
	for dir, root := range map[string]string{repo: repo, filepath.Join(repo, "sub"): repo, tree: tree} {
		info, err := At(dir)
		if err != nil || info.Root != root || info.GitDir != filepath.Join(repo, ".git") {
			t.Errorf("At(%s) = %+v, %v", dir, info, err)
		}
	}
	// A repository git cannot read must not look like a plain folder.
	if err := os.Remove(filepath.Join(repo, ".git", "HEAD")); err != nil {
		t.Fatal(err)
	}
	if _, err := At(filepath.Join(repo, "sub")); err == nil || errors.Is(err, ErrNotRepository) {
		t.Errorf("At in a damaged repository = %v", err)
	}
}

func run(t *testing.T, args ...string) {
	t.Helper()
	if out, err := gitcmd.Command(args...).CombinedOutput(); err != nil {
		t.Fatalf("git %v: %v\n%s", args, err, out)
	}
}
