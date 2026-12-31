package testkit

import (
	"errors"
	"os"
	"os/exec"
	"slices"
	"strings"
	"testing"
)

// Search returns the files in which ripgrep finds text, searching dir the way AI
// tools do. Without ripgrep the test is skipped, except in CI, where it fails.
func Search(t testing.TB, dir, text string) []string {
	t.Helper()
	rg, err := exec.LookPath("rg")
	if err != nil {
		if os.Getenv("CI") != "" {
			t.Fatal("ripgrep is not installed")
		}
		t.Skip("ripgrep is not installed")
	}
	c := exec.Command(rg, "--no-config", "--files-with-matches", "--null", "--fixed-strings", "--", text, ".")
	c.Dir = dir
	out, err := c.Output()
	var exit *exec.ExitError
	if errors.As(err, &exit) && exit.ExitCode() == 1 {
		return nil // nothing found
	}
	if err != nil {
		t.Fatalf("rg: %v", err)
	}
	var found []string
	for _, f := range strings.Split(strings.TrimSuffix(string(out), "\x00"), "\x00") {
		found = append(found, strings.TrimPrefix(f, "./"))
	}
	slices.Sort(found)
	return found
}

// WouldAdd returns what `git add -A` would stage in repo.
func WouldAdd(t testing.TB, repo string) []string {
	t.Helper()
	index := t.TempDir() + "/index"
	if b, err := os.ReadFile(repo + "/.git/index"); err == nil {
		if err := os.WriteFile(index, b, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	// A real add into a copy of the index: a dry run cannot print every name exactly.
	c := exec.Command("git", "-C", repo, "add", "-A")
	c.Env = append(os.Environ(), "GIT_INDEX_FILE="+index)
	if out, err := c.CombinedOutput(); err != nil {
		t.Fatalf("git add -A: %v\n%s", err, out)
	}
	c = exec.Command("git", "-C", repo, "diff", "--cached", "--name-only", "--no-renames", "-z")
	c.Env = append(os.Environ(), "GIT_INDEX_FILE="+index)
	out, err := c.Output()
	if err != nil {
		t.Fatalf("git diff: %v", err)
	}
	var paths []string
	for _, p := range strings.Split(string(out), "\x00") {
		if p != "" {
			paths = append(paths, p)
		}
	}
	return paths
}
