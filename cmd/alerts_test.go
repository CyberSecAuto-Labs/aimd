package cmd_test

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/CyberSecAuto-Labs/aimd/cmd"
)

// background is `aimd watch` as the background service runs it. It saves only when told.
type background struct {
	*user
	out *buffer

	mu    sync.Mutex
	later time.Duration // how far the clock is ahead
	shown []string
	stop  func() error
}

func startService(u *user, args ...string) *background {
	u.t.Helper()
	return startServiceWith(u, "", args...)
}

// startServiceWith is startService with a path where new versions of aimd appear. The
// service flag is set if there are no others.
func startServiceWith(u *user, program string, args ...string) *background {
	u.t.Helper()
	if program != "" && len(args) == 0 {
		args = []string{"--service"}
	}
	s := &background{user: u, out: &buffer{}}
	c := cmd.New(cmd.Env{In: strings.NewReader(""), Out: s.out, Err: s.out,
		Program: program, LookEvery: 50 * time.Millisecond,
		Quiet: 30 * time.Millisecond, Longest: time.Second, Sweep: 200 * time.Millisecond,
		Now: func() time.Time {
			s.mu.Lock()
			defer s.mu.Unlock()
			return time.Now().Add(s.later)
		},
		Notify: func(title, text string) error {
			s.mu.Lock()
			defer s.mu.Unlock()
			s.shown = append(s.shown, title+": "+text)
			return nil
		},
	})
	c.SetArgs(append([]string{"watch"}, args...))
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- c.ExecuteContext(ctx) }()
	s.stop = sync.OnceValue(func() error {
		cancel()
		return <-done
	})
	u.t.Cleanup(func() { _ = s.stop() })
	return s
}

func (s *background) wait(d time.Duration) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.later += d
}

func (s *background) notes() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return slices.Clone(s.shown)
}

// want waits for these notifications, and a little for others that must not come.
func (s *background) want(want ...string) {
	s.t.Helper()
	for end := time.Now().Add(20 * time.Second); len(s.notes()) < len(want) && time.Now().Before(end); {
		time.Sleep(20 * time.Millisecond)
	}
	s.rounds(2)
	if got := s.notes(); !slices.Equal(got, want) {
		s.t.Fatalf("notifications:\n%s\nwant:\n%s\nlog:\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"), s.out)
	}
}

// rounds waits until every project was looked at n times more.
func (s *background) rounds(n int) {
	s.t.Helper()
	for i := range n {
		name := fmt.Sprintf("notes/round-%d-%d", i, time.Now().UnixNano())
		s.Git.Write(name, name)
		waitFor(s.t, "round", s.out, func() bool { return s.Saved(s.Git)[name] != "" })
	}
}

const (
	oneHeld = "aimd: app: 1 file needs an answer. Run `aimd save` there"
	visible = "aimd: app: Git can see a private file. Run `aimd status` there"
	unknown = "aimd: Saves are not pushed, because another machine saved something. Run `aimd save` to decide"
	failing = "aimd: app: saving fails. Run `aimd status` there"
	waiting = "aimd: Nothing could be pushed for a day. Run `aimd save` to see why"
)

func TestNotifiesOncePerProblem(t *testing.T) {
	u := tracking(t)
	s := startService(u, "--service")
	s.rounds(1)
	s.want()
	u.Git.Write("notes/.env", "TOKEN=1")
	s.want(oneHeld)
	u.Git.Write("notes/.env", "TOKEN=2")
	s.want(oneHeld)
	u.Git.Write("notes/id_rsa", "x") // another one
	s.want(oneHeld, "aimd: app: 2 files need an answer. Run `aimd save` there")
	u.Git.Remove("notes/.env", "notes/id_rsa")
	s.rounds(2)
	u.Git.Write("notes/.env", "TOKEN=1") // solved, and here again
	s.want(oneHeld, "aimd: app: 2 files need an answer. Run `aimd save` there", oneHeld)
	if got := strings.Join(s.notes(), "\n"); strings.Contains(got, ".env") || strings.Contains(got, "id_rsa") {
		t.Errorf("a file is named:\n%s", got)
	}
}

func TestNotifiesAboutDeletions(t *testing.T) {
	u := tracking(t)
	s := startService(u, "--service")
	s.rounds(1)
	u.Git.Remove("AGENTS.md", "notes/a", "notes/b")
	s.want("aimd: app: 3 files need an answer. Run `aimd save` there")
}

func TestNotifiesAboutVisibleFiles(t *testing.T) {
	u := tracking(t)
	s := startService(u, "--service")
	s.rounds(1)
	u.Git.Write(".gitignore", "!AGENTS.md\n")
	s.want(visible)
}

func TestNotifiesAboutSavesFromElsewhere(t *testing.T) {
	u := tracking(t)
	s := startService(u, "--service")
	s.rounds(1)
	u.SaveElsewhere(u.Git, "AGENTS.md", "from the desktop")
	s.want(unknown)
	// Without a connection for a while, it is still the same problem.
	for _, move := range [][2]string{{u.Remote, u.Remote + "-away"}, {u.Remote + "-away", u.Remote}} {
		if err := os.Rename(move[0], move[1]); err != nil {
			t.Fatal(err)
		}
		s.rounds(2)
	}
	s.want(unknown)
}

func TestNotifiesAboutLongFailures(t *testing.T) {
	u := tracking(t)
	s := startService(u, "--service")
	s.rounds(1)
	away := u.Git.Root + "-away"
	if err := os.Rename(u.Git.Root, away); err != nil {
		t.Fatal(err)
	}
	waitFor(t, "word about the missing project", s.out, func() bool { return strings.Contains(s.out.String(), "app: not watched") })
	s.wait(14 * time.Minute)
	time.Sleep(600 * time.Millisecond)
	if got := s.notes(); len(got) > 0 {
		t.Errorf("after 14 minutes: %q", got)
	}
	s.wait(61 * time.Second)
	waitFor(t, "notification", s.out, func() bool { return len(s.notes()) == 1 })
	if err := os.Rename(away, u.Git.Root); err != nil {
		t.Fatal(err)
	}
	s.want(failing)
}

func TestNotifiesAboutUnpushedSaves(t *testing.T) {
	u := tracking(t)
	s := startService(u, "--service")
	s.rounds(1)
	if err := os.Rename(u.Remote, u.Remote+"-away"); err != nil {
		t.Fatal(err)
	}
	s.rounds(1)
	s.wait(23 * time.Hour)
	s.want()
	s.wait(61 * time.Minute)
	s.want(waiting)
}

func TestOnlyTheServiceNotifies(t *testing.T) {
	u := tracking(t)
	u.Git.Write("notes/.env", "TOKEN=1")
	s := startService(u)
	s.rounds(2)
	s.want()
}

func TestServiceLogStaysSmall(t *testing.T) {
	u := tracking(t)
	log := filepath.Join(t.TempDir(), "aimd.log")
	if err := os.WriteFile(log, []byte(strings.Repeat("old line\n", 1<<20/9+1)), 0o600); err != nil {
		t.Fatal(err)
	}
	s := startService(u, "--service", "--log", log)
	s.rounds(1)
	if fi, err := os.Stat(log); err != nil || fi.Size() > 1000 {
		t.Errorf("the log has %d bytes, %v", fi.Size(), err)
	}
	if fi, err := os.Stat(log + ".1"); err != nil || fi.Size() < 1<<20 {
		t.Errorf("the older log: %v", err)
	}
	if err := s.stop(); err != nil {
		t.Error(err)
	}
}

func TestServiceFlagsAreNotAdvertised(t *testing.T) {
	u := newUser(t)
	if out := u.ok("watch", "--help"); strings.Contains(out, "--service") || strings.Contains(out, "--log") {
		t.Errorf("help has flags for the service only:\n%s", out)
	}
}
