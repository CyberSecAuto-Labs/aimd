package cmd

import (
	"cmp"
	"context"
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
		case now == nil, same(now, mine), same(now, broken):
			seen = nil
		case !same(now, seen):
			seen = now
		case !starts(ctx, program):
			if ctx.Err() == nil {
				broken = now
				l.print("there is a new version of aimd, but it does not start; going on with this one")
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

// starts reports whether the program runs and knows how to be a service. An old one does
// not, and would end at once every time the system starts it.
func starts(ctx context.Context, program string) bool {
	ctx, cancel := context.WithTimeout(ctx, 20*time.Second)
	defer cancel()
	out, err := exec.CommandContext(ctx, program, "watch", "--service", "--log", "x", "--help").Output() //nolint:gosec // the program this is an older version of
	return err == nil && strings.Contains(string(out), "aimd")
}
