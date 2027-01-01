package cmd

import (
	"cmp"
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"
)

// untilReplaced ends the service once another version of aimd was installed. The system
// then starts that one. An upgrade is not a single step: the program can be missing for
// a while, or be there before it may run. So the new one must be the same at two looks,
// and be able to start. Until then, this version goes on.
func (a *app) untilReplaced(ctx context.Context, l *watchLog, end func()) {
	// The very path that the system starts.
	program := cmp.Or(a.Program, os.Args[0])
	if !filepath.IsAbs(program) {
		return
	}
	mine := look(program) // if there is none, whatever comes is new
	var seen, broken os.FileInfo
	// What does not start may only lack something that is still on its way. Ask it again,
	// less and less often, but at least once an hour.
	pause, left := 0, 0
	every := time.NewTicker(cmp.Or(a.LookEvery, time.Minute))
	defer every.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-every.C:
		}
		now := look(program)
		switch {
		case now == nil, same(now, mine):
			seen = nil
		case same(now, broken) && left > 0:
			left--
		case !same(now, seen):
			seen = now
		case !starts(ctx, program, a.store):
			if ctx.Err() == nil {
				if !same(now, broken) {
					l.print("there is a new version of aimd, but it does not start; going on with this one")
					broken, pause = now, 0
				}
				pause = min(2*pause+1, 60)
				left = pause
			}
		case !same(look(program), now):
			seen = nil
		default:
			l.print("there is a new version of aimd; starting that one")
			end()
			return
		}
	}
}

// same reports whether nobody has touched the program in between.
func same(a, b os.FileInfo) bool {
	return a != nil && b != nil && os.SameFile(a, b) && a.Size() == b.Size() && a.ModTime().Equal(b.ModTime()) && a.Mode() == b.Mode()
}

// look returns nil if the program is not there.
func look(program string) os.FileInfo {
	fi, err := os.Stat(program) //nolint:gosec // the path that this very program was started with
	if err != nil {
		return nil
	}
	return fi
}

// starts reports whether the program can be the service, with the store and the projects
// that there are. If not, it would end at once every time the system starts it.
func starts(ctx context.Context, program, store string) bool {
	ctx, cancel := context.WithTimeout(ctx, 20*time.Second)
	defer cancel()
	try := func(last ...string) (string, error) {
		args := append([]string{"watch", "--service", "--log", "x", "--store", store}, last...)
		out, err := exec.CommandContext(ctx, program, args...).Output() //nolint:gosec // another version of this program
		return string(out), err                                         //nolint:wrapcheck // only looked at below
	}
	out, err := try("--check")
	var failed *exec.ExitError
	if errors.As(err, &failed) && strings.Contains(string(failed.Stderr), "unknown flag: --check") {
		// An older one. It is enough if it knows the other flags.
		out, err = try("--help")
	}
	return err == nil && strings.Contains(out, "aimd")
}
