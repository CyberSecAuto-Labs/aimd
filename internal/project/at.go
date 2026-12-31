package project

import (
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"

	"github.com/CyberSecAuto-Labs/aimd/internal/gitcmd"
)

// ErrNotRepository is returned by At outside of any Git repository.
var ErrNotRepository = errors.New("not a git repository")

// At returns the repository around dir. If there seems to be one that git cannot
// read, that is another error than ErrNotRepository: taking it for a plain folder
// would leave files visible to it.
func At(dir string) (*Info, error) {
	out, err := gitcmd.Command("-C", dir, "rev-parse", "--show-toplevel").Output()
	if err != nil {
		var exit *exec.ExitError
		if !errors.As(err, &exit) {
			return nil, fmt.Errorf("running git: %w", err)
		}
		message := strings.TrimSpace(string(exit.Stderr))
		if at := gitFolderAbove(dir); at != "" {
			return nil, fmt.Errorf("git cannot read the repository at %s: %s", at, message)
		}
		if !strings.Contains(message, "not a git repository") {
			return nil, fmt.Errorf("asking git about %s: %s", dir, message)
		}
		return nil, ErrNotRepository
	}
	info, err := detectWithRoot(strings.TrimSuffix(string(out), "\n"))
	if err != nil {
		return nil, err
	}
	exclude, err := ExcludePath(info.Root)
	if err != nil {
		return nil, err
	}
	info.GitDir = filepath.Dir(filepath.Dir(exclude))
	return info, nil
}

func gitFolderAbove(dir string) string {
	for {
		if _, err := os.Lstat(filepath.Join(dir, ".git")); err == nil {
			return dir
		}
		up := filepath.Dir(dir)
		if up == dir {
			return ""
		}
		dir = up
	}
}
