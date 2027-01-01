package testkit

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/CyberSecAuto-Labs/aimd/internal/engine"
	"github.com/CyberSecAuto-Labs/aimd/internal/lock"
)

// crashed is what a stopped operation panics with. Unlike an error, no code on the
// way can take it for something else, or clean up because of it.
type crashed struct{}

// Crash is an operation to interrupt.
type Crash struct {
	// Setup returns a world that is ready for Op.
	Setup func(t *testing.T) *World
	Op    func(w *World, e *engine.Engine) error
	// Between saves something else before Op is tried again.
	Between func(w *World)
	// Stopped checks the state right after the interruption, before anything else ran.
	Stopped func(t *testing.T, w *World, step string)
	// Check checks the state after the second try.
	Check func(t *testing.T, w *World, step string)
}

// StopAt runs op until e's n-th step, counted from 0, and returns that step's name.
// If op ends before that, the name is empty and err is what op returned.
func StopAt(e *engine.Engine, n int, op func() error) (step string, err error) {
	e.Step = func(name string) error {
		if n--; n >= 0 {
			return nil
		}
		step = name
		panic(crashed{})
	}
	defer func() {
		if r := recover(); r != nil && r != any(crashed{}) {
			panic(r)
		}
	}()
	return "", op()
}

// AtEveryStep runs Op once to learn its steps. Then, for each step, it starts from a
// new world, stops Op there, saves something else, tries Op again and checks.
//
// The steps are shared out to several processes, each working on one at a time. As
// goroutines of one process they would start so many git commands at once that on
// macOS some never start: before Go 1.27, a race detector build can hang there.
func (c Crash) AtEveryStep(t *testing.T) {
	t.Helper()
	var steps []string
	w := c.Setup(t)
	e := w.Engine()
	e.Step = func(name string) error {
		steps = append(steps, name)
		return nil
	}
	if err := c.Op(w, e); err != nil {
		t.Fatalf("without an interruption: %v", err)
	}
	c.Check(t, w, "none")
	if len(steps) == 0 {
		t.Fatal("the operation has no steps")
	}

	Each(t, steps, func(t *testing.T, i int) { c.atStep(t, i, steps[i]) })
}

// Each runs a subtest for every name, shared out to several processes. It must be
// the last thing in a test, and what comes before runs in each of them.
func Each(t *testing.T, names []string, run func(t *testing.T, i int)) {
	t.Helper()
	share := os.Getenv(shareVar)
	if share == "" {
		shareOut(t, min(runtime.NumCPU(), 8, len(names)), len(names))
		return
	}
	var mine, of int
	if _, err := fmt.Sscanf(share, "%d/%d", &mine, &of); err != nil {
		t.Fatalf("%s=%s: %v", shareVar, share, err)
	}
	for i := mine; i < len(names); i += of {
		t.Run(fmt.Sprintf("%02d %s", i, names[i]), func(t *testing.T) { run(t, i) })
	}
}

const shareVar = "AIMD_TEST_SHARE"

// shareOut runs the current test in n processes, which together do all steps.
func shareOut(t *testing.T, n, steps int) {
	t.Helper()
	// A little before go test gives up, so that there is time to show what happened.
	ctx, cancel := context.Background(), func() {}
	if end, ok := t.Deadline(); ok {
		ctx, cancel = context.WithDeadline(ctx, end.Add(-time.Until(end)/20))
	}
	defer cancel()
	out := make([]string, n)
	failed := make([]error, n)
	var all sync.WaitGroup
	for i := range n {
		all.Go(func() {
			c := exec.CommandContext(ctx, os.Args[0], "-test.run=^"+t.Name()+"$", "-test.v", "-test.timeout=0")
			c.Env = append(os.Environ(), fmt.Sprintf("%s=%d/%d", shareVar, i, n))
			b, err := c.CombinedOutput()
			out[i], failed[i] = string(b), err
		})
	}
	all.Wait()
	done := 0
	for i := range n {
		done += strings.Count(out[i], "    --- PASS: "+t.Name()+"/")
		if failed[i] != nil {
			t.Errorf("process %d: %v\n%s", i, failed[i], out[i])
		}
	}
	if done != steps && !t.Failed() {
		t.Errorf("%d of %d steps were tested", done, steps)
	}
}

func (c Crash) atStep(t *testing.T, i int, name string) {
	t.Helper()
	w := c.Setup(t)
	e := w.Engine()
	if step, err := StopAt(e, i, func() error { return c.Op(w, e) }); step != name {
		t.Fatalf("stopped at %q instead of %q; the operation returned %v", step, name, err)
	}
	if c.Stopped != nil {
		c.Stopped(t, w, name)
	}
	if c.Between != nil {
		c.Between(w)
	}
	if err := c.Op(w, w.Engine()); err != nil {
		t.Fatalf("second try: %v", err)
	}
	c.Check(t, w, name)
}

// HoldLock takes the store lock, as another aimd would, until the test ends.
func HoldLock(t testing.TB, storeDir string) {
	t.Helper()
	h, err := lock.Acquire(storeDir, lock.Exclusive)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = h.Release() })
}

// HoldWatch makes it look as if `aimd watch` were running.
func HoldWatch(t testing.TB, storeDir string) {
	t.Helper()
	held, err := lock.AcquireWatchPresence(storeDir)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = held.Release() })
}
