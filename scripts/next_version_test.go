// Package scripts_test covers the release scripts.
package scripts_test

import (
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

func TestNextVersion(t *testing.T) {
	script, err := filepath.Abs("next-version.sh")
	if err != nil {
		t.Fatal(err)
	}
	cases := []struct {
		name    string
		tags    []string // all on the first commit
		commits []string
		want    string
	}{
		{"pre-release counts past nine", []string{"v0.1.0-alpha.9", "v0.1.0-alpha.10"}, []string{"fix(cmd): x"}, "v0.1.0-alpha.11"},
		{"pre-release ignores the level", []string{"v0.1.0-alpha.1"}, []string{"feat!: x"}, "v0.1.0-alpha.2"},
		{"stable wins over its pre-releases", []string{"v0.1.0-alpha.10", "v0.1.0"}, []string{"fix: x"}, "v0.1.1"},
		{"feature", []string{"v0.1.4"}, []string{"fix: x", "feat(sync): y"}, "v0.2.0"},
		{"breaking below 1.0", []string{"v0.1.4"}, []string{"fix(cmd)!: x"}, "v0.2.0"},
		{"breaking footer", []string{"v1.2.3"}, []string{"fix: x\n\nBREAKING CHANGE: y"}, "v2.0.0"},
		{"nothing to release", []string{"v0.1.0"}, []string{"ci: a", "docs: b", "test(cmd): c", "chore(deps): d", "fix(ci): e", "fixture: f"}, ""},
		{"no commits", []string{"v0.1.0"}, nil, ""},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			git := func(args ...string) {
				t.Helper()
				args = append([]string{"-C", dir, "-c", "user.name=x", "-c", "user.email=x@example.com", "-c", "commit.gpgsign=false", "-c", "tag.gpgsign=false"}, args...)
				if out, err := exec.Command("git", args...).CombinedOutput(); err != nil {
					t.Fatalf("git %v: %v\n%s", args, err, out)
				}
			}
			git("init", "-b", "main")
			git("commit", "--allow-empty", "-m", "feat: start")
			for _, tag := range tc.tags {
				git("tag", tag)
			}
			for _, msg := range tc.commits {
				git("commit", "--allow-empty", "-m", msg)
			}
			run := func(commit string) string {
				t.Helper()
				cmd := exec.Command("sh", script, commit)
				cmd.Dir = dir
				out, err := cmd.Output()
				if err != nil {
					t.Fatalf("next-version.sh: %v", err)
				}
				return strings.TrimSpace(string(out))
			}
			if got := run("HEAD"); got != tc.want {
				t.Errorf("got %q, want %q", got, tc.want)
			}
			// CI can finish out of order: a commit already covered by a newer tag
			// must not be released again.
			if len(tc.commits) > 1 {
				git("tag", "v9.0.0")
				if got := run("HEAD~1"); got != "" {
					t.Errorf("already released commit got %q", got)
				}
			}
		})
	}
}
