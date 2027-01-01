// Package gitcmd builds the git commands aimd runs.
package gitcmd

import (
	"context"
	"os"
	"os/exec"
	"slices"
	"strings"
)

// repoVars are the environment variables that tie git to one particular
// repository. They take precedence over `git -C`, and git exports some of them to
// hooks, so inheriting one would make a command meant for the private store act
// on the user's project instead (or the reverse).
//
// This is the list printed by `git rev-parse --local-env-vars` plus GIT_NAMESPACE,
// minus GIT_CONFIG_COUNT: that one carries settings a user or CI job chose to
// apply to every repository, such as credentials and URL rewrites.
var repoVars = []string{
	"GIT_ALTERNATE_OBJECT_DIRECTORIES",
	"GIT_COMMON_DIR",
	"GIT_CONFIG",
	"GIT_CONFIG_PARAMETERS",
	"GIT_DIR",
	"GIT_GRAFT_FILE",
	"GIT_IMPLICIT_WORK_TREE",
	"GIT_INDEX_FILE",
	"GIT_NAMESPACE",
	"GIT_NO_REPLACE_OBJECTS",
	"GIT_OBJECT_DIRECTORY",
	"GIT_PREFIX",
	"GIT_REPLACE_REF_BASE",
	"GIT_SHALLOW_FILE",
	"GIT_WORK_TREE",
}

// Command returns a git command that finds its repository only from its
// arguments and working directory. Output is forced to English so callers can
// match on it regardless of the user's locale.
func Command(args ...string) *exec.Cmd {
	return CommandContext(context.Background(), args...)
}

// CommandContext is Command, stopped when ctx ends.
func CommandContext(ctx context.Context, args ...string) *exec.Cmd {
	cmd := exec.CommandContext(ctx, "git", args...) //nolint:gosec // always git, and never through a shell
	cmd.Env = append(cleanEnv(os.Environ()), "LC_ALL=C", "LANG=C")
	return cmd
}

func cleanEnv(env []string) []string {
	return slices.DeleteFunc(slices.Clone(env), func(kv string) bool {
		name, _, _ := strings.Cut(kv, "=")
		return slices.Contains(repoVars, name)
	})
}
