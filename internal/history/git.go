package history

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"time"

	"github.com/CyberSecAuto-Labs/aimd/internal/gitcmd"
	"github.com/CyberSecAuto-Labs/aimd/internal/redact"
)

// networkTimeout ends a transfer that hangs, such as a connection that died while
// the computer slept. The store stays locked during a transfer, so without a limit
// every other aimd command would wait forever.
const networkTimeout = 10 * time.Minute

// settings apply to every git command in the store.
var settings = []string{
	// Flush objects and branch moves to disk before a save counts as done.
	"-c", "core.fsync=all",
	"-c", "core.fsyncMethod=fsync",
	// The user's own hooks are meant for their projects.
	"-c", "core.hooksPath=" + os.DevNull,
	"-c", "push.followTags=false",
	// Refuse names that would become a .git folder on another system.
	"-c", "core.protectHFS=true",
	"-c", "core.protectNTFS=true",
	// On macOS git would otherwise look for "é" in one encoding when the saved
	// name uses the other.
	"-c", "core.precomposeunicode=false",
}

// environment applies to every git command in the store.
var environment = []string{
	// A fixed identity, whatever the user's git settings and environment say.
	"GIT_AUTHOR_NAME=aimd-bot",
	"GIT_AUTHOR_EMAIL=aimd-bot@cybersecauto-labs.org",
	"GIT_COMMITTER_NAME=aimd-bot",
	"GIT_COMMITTER_EMAIL=aimd-bot@cybersecauto-labs.org",
	// Read what is really stored, not what somebody put in its place.
	"GIT_NO_REPLACE_OBJECTS=1",
	"GIT_GRAFT_FILE=" + os.DevNull,
}

// gitError is a failed git command. Its text never contains credentials.
type gitError struct {
	verb   string
	output string
	code   int
	err    error
}

func (e *gitError) Error() string {
	if e.output == "" {
		return "git " + e.verb + ": " + e.err.Error()
	}
	return "git " + e.verb + ": " + e.output
}

func (e *gitError) Unwrap() error { return e.err }

// command is one git command in a repository.
type command struct {
	dir   string
	args  []string // the first one names the command
	in    []byte
	out   io.Writer // instead of returning the output
	index string    // alternative index file
	fresh bool      // dir is not a repository yet
	quiet bool      // never ask for a password or passphrase
	limit time.Duration
}

// gitLock is locked by every git command that aimd runs in the store, for as long as
// the command runs, even if aimd itself is gone by then.
const gitLock = "aimd-git.lock"

// prepare returns the command ready to start. The caller must call release once it was
// started or is not needed.
func (c command) prepare(ctx context.Context) (cmd *exec.Cmd, release func(), err error) {
	full := []string{"-C", c.dir}
	if !c.fresh {
		// Named outright, because the repository's own settings can point its
		// files at another folder.
		full = append(full, "--git-dir="+filepath.Join(c.dir, ".git"), "--work-tree="+c.dir)
	}
	full = append(full, settings...)
	cmd = gitcmd.CommandContext(ctx, append(full, c.args...)...)
	// After a timeout, let git stop its helpers. One that stays, such as ssh, must
	// not keep us waiting for its output.
	cmd.Cancel = func() error { return cmd.Process.Signal(syscall.SIGTERM) }
	cmd.WaitDelay = 5 * time.Second
	cmd.Env = append(cmd.Env, environment...)
	if c.index != "" {
		cmd.Env = append(cmd.Env, "GIT_INDEX_FILE="+c.index)
	}
	if c.quiet {
		cmd.Env = append(cmd.Env, "GIT_TERMINAL_PROMPT=0", "GIT_ASKPASS=false", "SSH_ASKPASS=false", "SSH_ASKPASS_REQUIRE=force")
	}
	release = func() {}
	// Transfers may start helpers that stay, such as one that remembers passwords, and
	// would keep the lock.
	if !c.fresh && c.limit == 0 {
		f, err := os.Open(filepath.Join(c.dir, ".git", gitLock))
		if errors.Is(err, fs.ErrNotExist) {
			return cmd, release, nil // the first ClearLeftovers makes it
		}
		if err != nil {
			return nil, nil, fmt.Errorf("git %s: %w", c.args[0], err)
		}
		if err := flock(f, syscall.LOCK_SH); err != nil {
			_ = f.Close()
			return nil, nil, fmt.Errorf("git %s: %w", c.args[0], err)
		}
		cmd.ExtraFiles = []*os.File{f}
		release = func() { _ = f.Close() } // git has its own copy
	}
	return cmd, release, nil
}

func flock(f *os.File, how int) error {
	for {
		if err := syscall.Flock(int(f.Fd()), how); !errors.Is(err, syscall.EINTR) {
			return err //nolint:wrapcheck // the callers say what this was for
		}
	}
}

func (c command) run() ([]byte, error) {
	ctx := context.Background()
	if c.limit > 0 {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, c.limit)
		defer cancel()
	}
	cmd, release, err := c.prepare(ctx)
	if err != nil {
		return nil, err
	}
	defer release()
	cmd.Stdin = bytes.NewReader(c.in)
	var out, errOut bytes.Buffer
	cmd.Stdout, cmd.Stderr = &out, &errOut
	if c.out != nil {
		cmd.Stdout = c.out
	}
	if err := cmd.Run(); err != nil {
		ge := &gitError{verb: c.args[0], output: redact.Text(strings.TrimSpace(errOut.String())), code: -1, err: err}
		var exit *exec.ExitError
		if errors.As(err, &exit) {
			ge.code = exit.ExitCode()
		}
		if ctx.Err() != nil {
			ge.output = fmt.Sprintf("no answer within %s; the transfer may or may not have completed", c.limit)
		}
		return out.Bytes(), ge
	}
	return out.Bytes(), nil
}

// git runs one git command in the store.
func (s *Store) git(args ...string) ([]byte, error) {
	return command{dir: s.dir, args: args}.run()
}

// line is git for commands that print one value.
func (s *Store) line(args ...string) (string, error) {
	out, err := s.git(args...)
	return strings.TrimSpace(string(out)), err
}

func (s *Store) network(args ...string) ([]byte, error) {
	return command{dir: s.dir, args: args, quiet: s.Quiet, limit: networkTimeout}.run()
}

// exitedWith reports whether err is git exiting with code.
func exitedWith(err error, code int) bool {
	var ge *gitError
	return errors.As(err, &ge) && ge.code == code
}
