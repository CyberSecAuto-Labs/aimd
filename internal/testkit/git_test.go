package testkit_test

import (
	"os"
	"strings"
	"testing"

	"github.com/CyberSecAuto-Labs/aimd/internal/testkit"
)

func TestMain(m *testing.M) { testkit.Main(m) }

func TestBranchFilesReadsOnlyOneProject(t *testing.T) {
	repo := testkit.NewRemote(t)
	blob := strings.TrimSpace(testkit.GitIn(t, repo, []byte("a\r\n"), "hash-object", "-w", "--stdin"))
	var index strings.Builder
	for _, p := range []string{"projects/k/files/d/x y", "projects/k/project.json", "projects/other/files/z"} {
		index.WriteString("100644 " + blob + " 0\t" + p + "\x00")
	}
	testkit.GitIn(t, repo, []byte(index.String()), "update-index", "-z", "--index-info")
	tree := strings.TrimSpace(testkit.Git(t, repo, "write-tree"))
	commit := strings.TrimSpace(testkit.Git(t, repo, "commit-tree", tree, "-m", "x"))
	testkit.Git(t, repo, "update-ref", "refs/heads/main", commit)

	got := testkit.BranchFiles(t, repo, "k")
	if len(got) != 1 || got["d/x y"] != "a\r\n" {
		t.Errorf("BranchFiles = %q", got)
	}
}

func TestMainKeepsAwayFromRealData(t *testing.T) {
	if home := os.Getenv("AIMD_HOME"); !strings.Contains(home, "aimd-test-home-") {
		t.Errorf("AIMD_HOME = %q, want a temporary folder", home)
	}
}

func TestGitIgnoresTheCallersRepository(t *testing.T) {
	a, b := testkit.NewRemote(t), testkit.NewRemote(t)
	t.Setenv("GIT_DIR", a)
	testkit.Git(t, b, "config", "aimd.test", "yes")
	if got := testkit.Git(t, b, "config", "--file", b+"/config", "aimd.test"); got != "yes\n" {
		t.Errorf("the setting is not in the repository it was meant for: %q", got)
	}
}
