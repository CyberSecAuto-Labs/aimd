package cmd_test

import (
	"bytes"
	"context"
	"maps"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/CyberSecAuto-Labs/aimd/cmd"
)

// buffer can be read while a command still writes to it.
type buffer struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (b *buffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.b.Write(p) //nolint:wrapcheck // never fails
}

func (b *buffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.b.String()
}

// startWatch runs `aimd watch` with short times until stop is called.
func startWatch(t *testing.T) (out *buffer, stop func() error) {
	t.Helper()
	out = &buffer{}
	c := cmd.New(cmd.Env{In: strings.NewReader(""), Out: out, Err: out, Terminal: true,
		Quiet: 100 * time.Millisecond, Longest: time.Second, Sweep: 500 * time.Millisecond})
	c.SetArgs([]string{"watch", "--all"}) // services may still use --all
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- c.ExecuteContext(ctx) }()
	stop = sync.OnceValue(func() error {
		cancel()
		return <-done
	})
	t.Cleanup(func() { _ = stop() })
	return out, stop
}

func waitFor(t *testing.T, what string, out *buffer, done func() bool) {
	t.Helper()
	for end := time.Now().Add(20 * time.Second); !done(); time.Sleep(20 * time.Millisecond) {
		if time.Now().After(end) {
			t.Fatalf("no %s; printed:\n%s", what, out)
		}
	}
}

func TestWatch(t *testing.T) {
	u := tracking(t)
	u.Plain.Write("todo/x", "x 1")
	u.Track(u.Plain, "todo")
	u.Git.Write("notes/a", "while stopped")
	out, stop := startWatch(t)
	saved := func(want map[string]string) func() bool {
		return func() bool { return maps.Equal(u.Saved(u.Git), want) }
	}
	want := map[string]string{"AGENTS.md": "agents 1", "notes/a": "while stopped", "notes/b": "b 1"}
	waitFor(t, "save on start", out, saved(want))

	u.Git.Write("notes/.env", "TOKEN=1")
	u.Git.Write("notes/b", "2")
	want["notes/b"] = "2"
	waitFor(t, "save after a change", out, saved(want))
	waitFor(t, "word about the secret", out, func() bool { return strings.Contains(out.String(), "app: 1 file not saved") })

	// Another terminal tracks more. It is picked up without a restart.
	u.Git.Write("more/x", "1")
	u.ok("track", "more")
	u.Git.Write("more/x", "2")
	want["more/x"] = "2"
	waitFor(t, "save of a new path", out, saved(want))

	if _, err := u.run("reset", "--yes"); err == nil {
		t.Error("reset worked while watching")
	}
	u.Git.Write("AGENTS.md", "at the last moment")
	want["AGENTS.md"] = "at the last moment"
	if err := stop(); err != nil {
		t.Errorf("watch = %v", err)
	}
	u.WantSaved(u.Git, want)
	if strings.Contains(out.String(), "?") {
		t.Errorf("it asked something:\n%s", out)
	}
	if n := strings.Count(out.String(), "not saved"); n != 1 {
		t.Errorf("the held file was reported %d times:\n%s", n, out)
	}
}

func TestWatchGoesOnWithoutAMovedProject(t *testing.T) {
	u := tracking(t)
	u.Plain.Write("todo/x", "x 1")
	u.Track(u.Plain, "todo")
	if err := os.Rename(u.Git.Root, u.Git.Root+"-away"); err != nil {
		t.Fatal(err)
	}
	t.Chdir(filepath.Dir(u.Git.Root))
	out, stop := startWatch(t)
	u.Plain.Write("todo/x", "x 2")
	waitFor(t, "save", out, func() bool { return u.Saved(u.Plain)["todo/x"] == "x 2" })
	if err := stop(); err != nil {
		t.Errorf("watch = %v", err)
	}
	if n := strings.Count(out.String(), "app: not watched"); n != 1 {
		t.Errorf("the moved project was reported %d times:\n%s", n, out)
	}
}
