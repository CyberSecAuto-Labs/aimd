package cmd

import (
	"cmp"
	"context"
	"os"
	"os/exec"
	"strings"
	"time"
)

// untilReplaced ends the service once another version of aimd was installed. The system
// then starts that one. An upgrade is not a single step: the program can be missing for
// a while, or be there before it may run. So the new one must be the same at two looks,
// and be able to start. Until then, this version goes on.
func (a *app) untilReplaced(ctx context.Context, l *watchLog, end func()) {
	program, err := a.program()
	if err != nil {
		return
	}
	mine, err := os.Stat(program)
	if err != nil {
		return
	}
	var seen, broken os.FileInfo
	every := time.NewTicker(cmp.Or(a.LookEvery, time.Minute))
	defer every.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-every.C:
		}
		now, err := os.Stat(program)
		switch {
		case err != nil, same(now, mine), same(now, broken):
			seen = nil
		case !same(now, seen):
			seen = now
		case !starts(ctx, program):
			if ctx.Err() == nil {
				broken = now
				l.print("there is a new version of aimd, but it does not start; going on with this one")
			}
		default:
			l.print("there is a new version of aimd; starting that one")
			end()
			return
		}
	}
}

// same reports whether nobody has touched the program in between.
func same(a, b os.FileInfo) bool {
	return a != nil && b != nil && os.SameFile(a, b) && a.Size() == b.Size() && a.ModTime().Equal(b.ModTime())
}

func starts(ctx context.Context, program string) bool {
	ctx, cancel := context.WithTimeout(ctx, 20*time.Second)
	defer cancel()
	out, err := exec.CommandContext(ctx, program, "--version").Output() //nolint:gosec // the program this is an older version of
	return err == nil && strings.HasPrefix(string(out), "aimd ")
}
