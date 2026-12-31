package history

import (
	"bytes"
	"context"
	"errors"
	"os"
	"os/exec"
	"strings"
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
	// A fixed identity, so that commits work without the user's git settings.
	"-c", "user.name=aimd-bot",
	"-c", "user.email=aimd-bot@cybersecauto-labs.org",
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
	index string // alternative index file
	quiet bool   // never ask for a password or passphrase
	limit time.Duration
}

func (c command) run() ([]byte, error) {
	full := append([]string{"-C", c.dir}, settings...)
	ctx := context.Background()
	if c.limit > 0 {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, c.limit)
		defer cancel()
	}
	cmd := gitcmd.CommandContext(ctx, append(full, c.args...)...)
	// After a timeout, helpers such as ssh can outlive git and keep its output open.
	cmd.WaitDelay = 5 * time.Second
	if c.index != "" {
		cmd.Env = append(cmd.Env, "GIT_INDEX_FILE="+c.index)
	}
	if c.quiet {
		cmd.Env = append(cmd.Env, "GIT_TERMINAL_PROMPT=0", "GIT_ASKPASS=false", "SSH_ASKPASS=false", "SSH_ASKPASS_REQUIRE=force")
	}
	cmd.Stdin = bytes.NewReader(c.in)
	var out, errOut bytes.Buffer
	cmd.Stdout, cmd.Stderr = &out, &errOut
	if err := cmd.Run(); err != nil {
		ge := &gitError{verb: c.args[0], output: redact.Text(strings.TrimSpace(errOut.String())), code: -1, err: err}
		var exit *exec.ExitError
		if errors.As(err, &exit) {
			ge.code = exit.ExitCode()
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
