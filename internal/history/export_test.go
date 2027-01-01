package history

import (
	"context"
	"io"
)

// SetBeforeMove runs f after a commit is built and before the branch moves to it.
func (s *Store) SetBeforeMove(f func()) { s.beforeMove = f }

// StartGit starts a git command in the store that may outlive this process.
func (s *Store) StartGit(args ...string) (in io.WriteCloser, out io.ReadCloser, done func() error) {
	cmd, release, err := command{dir: s.dir, args: args}.prepare(context.Background())
	if err != nil {
		panic(err)
	}
	if in, err = cmd.StdinPipe(); err != nil {
		panic(err)
	}
	if out, err = cmd.StdoutPipe(); err != nil {
		panic(err)
	}
	if err := cmd.Start(); err != nil {
		panic(err)
	}
	release() // as if aimd were gone
	return in, out, cmd.Wait
}
