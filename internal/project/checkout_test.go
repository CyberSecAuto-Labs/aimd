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

func TestVerifyCheckout(t *testing.T) {
	base := t.TempDir()
	repo := filepath.Join(base, "repo")
	git(t, "init", repo)
	git(t, "-C", repo, "remote", "add", "origin", "https://u:tok@github.com/o/r.git")
	sub := filepath.Join(repo, "sub")
	if err := os.Mkdir(sub, 0o755); err != nil {
		t.Fatal(err)
	}
	alias := filepath.Join(base, "alias")
	if err := os.Symlink(repo, alias); err != nil {
		t.Fatal(err)
	}

	const key = "github.com~o~r"
	cases := []struct {
		name, path, key, wantErr string
	}{
		{"matching checkout", repo, key, ""},
		{"same checkout through a symlink", alias, key, ""},
		{"other project", repo, "github.com~o~other", "belongs to " + key},
		{"subfolder", sub, key, "subfolder"},
		{"no repository", base, key, "no git repository"},
		{"missing folder", filepath.Join(base, "gone"), key, "no git repository"},
		{"relative path", "repo", key, "not absolute"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			err := project.VerifyCheckout(tc.path, tc.key)
			if tc.wantErr == "" {
				if err != nil {
					t.Errorf("unexpected error: %v", err)
				}
				return
			}
			if err == nil || !strings.Contains(err.Error(), tc.wantErr) {
				t.Errorf("err = %v, want it to mention %q", err, tc.wantErr)
			}
		})
	}
}

func TestVerifyCheckout_NoRemote(t *testing.T) {
	repo := t.TempDir()
	git(t, "init", repo)
	root := git(t, "-C", repo, "rev-parse", "--show-toplevel")
	if err := project.VerifyCheckout(repo, project.DeriveKeyFromPath(root)); err != nil {
		t.Errorf("unexpected error: %v", err)
	}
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
