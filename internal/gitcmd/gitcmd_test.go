package gitcmd

import (
	"os/exec"
	"slices"
	"strings"
	"testing"
)

func TestCommandDropsRepositoryVariables(t *testing.T) {
	for _, v := range repoVars {
		t.Setenv(v, "x")
	}
	t.Setenv("GIT_CONFIG_COUNT", "0")
	t.Setenv("GIT_SSH_COMMAND", "ssh -v")

	env := Command("status").Env
	for _, kv := range env {
		if name, _, _ := strings.Cut(kv, "="); slices.Contains(repoVars, name) {
			t.Errorf("%s was inherited", name)
		}
	}
	for _, want := range []string{"GIT_CONFIG_COUNT=0", "GIT_SSH_COMMAND=ssh -v", "LC_ALL=C"} {
		if !slices.Contains(env, want) {
			t.Errorf("%s is missing", want)
		}
	}
}

// Catches variables that a newer git adds to its own list.
func TestRepoVarsCoverGitsOwnList(t *testing.T) {
	out, err := exec.Command("git", "rev-parse", "--local-env-vars").Output()
	if err != nil {
		t.Fatal(err)
	}
	for _, v := range strings.Fields(string(out)) {
		if v != "GIT_CONFIG_COUNT" && !slices.Contains(repoVars, v) {
			t.Errorf("git treats %s as repository-local but repoVars does not list it", v)
		}
	}
}
