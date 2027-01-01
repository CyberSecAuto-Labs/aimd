package cmd_test

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/CyberSecAuto-Labs/aimd/cmd"
	"github.com/CyberSecAuto-Labs/aimd/internal/output"
	"github.com/CyberSecAuto-Labs/aimd/internal/testkit"
)

// background is `aimd watch` as the background service runs it. It saves only when told.
type background struct {
	*user
	out *buffer

	mu    sync.Mutex
	later time.Duration // how far the clock is ahead
	shown []string
	show  func(text string) error // called for each notification, may be nil
	stop  func() error
}

func startService(u *user, args ...string) *background {
	u.t.Helper()
	return startBackground(u, nil, "", args...)
}

// startServiceWith is startService with a path where new versions of aimd appear. The
// service flag is set if there are no others.
func startServiceWith(u *user, program string, args ...string) *background {
	u.t.Helper()
	if len(args) == 0 {
		args = []string{"--service"}
	}
	return startBackground(u, nil, program, args...)
}

// startServiceTo is startService with a file for the output.
func startServiceTo(u *user, file *os.File, args ...string) *background {
	u.t.Helper()
	return startBackground(u, file, "", args...)
}

func startBackground(u *user, file *os.File, program string, args ...string) *background {
	u.t.Helper()
	s := &background{user: u, out: &buffer{}}
	var out io.Writer = s.out
	if file != nil {
		out = output.NewSafeWriter(file)
	}
	c := cmd.New(cmd.Env{In: strings.NewReader(""), Out: out, Err: out,
		Program: program, LookEvery: 50 * time.Millisecond,
		Quiet: 30 * time.Millisecond, Longest: time.Second, Sweep: 200 * time.Millisecond,
		Now: func() time.Time {
			s.mu.Lock()
			defer s.mu.Unlock()
			return time.Now().Add(s.later)
		},
		Notify: func(title, text string) error {
			s.mu.Lock()
			s.shown = append(s.shown, title+": "+text)
			show := s.show
			s.mu.Unlock()
			if show != nil {
				return show(text)
			}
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

// pushed waits until everything that was saved is in the private repository.
func (s *background) pushed() {
	s.t.Helper()
	tip := func(repo string) string { return testkit.Git(s.t, repo, "rev-parse", "main") }
	waitFor(s.t, "push", s.out, func() bool { return tip(s.Remote) == tip(s.StoreDir()) })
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
	const three = "aimd: app: 3 files need an answer. Run `aimd save` there"
	gone := []string{"AGENTS.md", "notes/a", "notes/b"}
	u.Git.Remove(gone...)
	s.want(three)
	for _, p := range gone {
		u.Git.Write(p, "back")
	}
	s.rounds(2)
	u.Git.Remove(gone...)
	s.want(three, three)
}

func TestNotifiesAboutVisibleFiles(t *testing.T) {
	u := tracking(t)
	s := startService(u, "--service")
	s.rounds(1)
	u.Git.Write(".gitignore", "!AGENTS.md\n")
	s.want(visible)
	u.Git.Write(".gitignore", "")
	s.rounds(2)
	u.Git.Write(".gitignore", "!AGENTS.md\n")
	s.want(visible, visible)
}

func TestNotifiesAboutSavesFromElsewhere(t *testing.T) {
	u := tracking(t)
	s := startService(u, "--service")
	s.rounds(1)
	s.pushed()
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
	u.ok("save", "--yes")
	s.rounds(2)
	s.pushed()
	u.SaveElsewhere(u.Git, "AGENTS.md", "from the desktop again")
	s.want(unknown, unknown)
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
	waitFor(t, "notification", s.out, func() bool {
		s.wait(time.Minute) // a save that was still going on may have started the time again
		return len(s.notes()) == 1
	})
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

	// Another command pushes, and the connection is gone again right away.
	if err := os.Rename(u.Remote+"-away", u.Remote); err != nil {
		t.Fatal(err)
	}
	u.ok("save")
	if err := os.Rename(u.Remote, u.Remote+"-away"); err != nil {
		t.Fatal(err)
	}
	s.wait(-24 * time.Hour) // the saves made from now on are new
	s.rounds(2)
	s.wait(25 * time.Hour)
	s.want(waiting, waiting)
}

func TestOnlyTheServiceNotifies(t *testing.T) {
	u := tracking(t)
	u.Git.Write("notes/.env", "TOKEN=1")
	s := startService(u)
	s.rounds(2)
	s.want()
}

// Output goes to the log as the system opened it, also after it was emptied.
func TestServiceLogStaysSmall(t *testing.T) {
	u := tracking(t)
	log := filepath.Join(t.TempDir(), "aimd.log")
	if err := os.WriteFile(log, []byte(strings.Repeat("old line\n", 1<<20/9+1)), 0o600); err != nil {
		t.Fatal(err)
	}
	f, err := os.OpenFile(log, os.O_APPEND|os.O_WRONLY, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = f.Close() }()
	s := startServiceTo(u, f, "--service", "--log", log)
	s.rounds(1)
	if err := s.stop(); err != nil {
		t.Error(err)
	}
	now, err := os.ReadFile(log)
	if err != nil || len(now) > 1000 || !strings.Contains(string(now), "watching;") || !strings.Contains(string(now), "stopped") {
		t.Errorf("the log has %d bytes: %.300q, %v", len(now), now, err)
	}
	if fi, err := os.Stat(log + ".1"); err != nil || fi.Size() < 1<<20 {
		t.Errorf("the older log: %v", err)
	}
}

func TestOnlyItsOwnLogIsTrimmed(t *testing.T) {
	u := tracking(t)
	long := strings.Repeat("x", 1<<20+1)
	u.Git.Write("AGENTS.md", long)
	for _, args := range [][]string{{"--service"}, {"--color=never"}} {
		f, err := os.Create(filepath.Join(t.TempDir(), "out"))
		if err != nil {
			t.Fatal(err)
		}
		s := startServiceTo(u, f, append(args, "--log", filepath.Join(u.Git.Root, "AGENTS.md"))...)
		s.rounds(1)
		if err := s.stop(); err != nil {
			t.Error(err)
		}
		out, _ := os.ReadFile(f.Name())
		_ = f.Close()
		if got := u.Git.Read("AGENTS.md"); got != long {
			t.Fatalf("the file has %d bytes now", len(got))
		}
		if n := strings.Count(string(out), "keeping this log small"); args[0] == "--service" && n != 1 {
			t.Errorf("said %d times that it cannot:\n%s", n, out)
		}
	}
}

// A slow desktop must not keep the last save from being made.
func TestSlowNotificationsDoNotDelaySaves(t *testing.T) {
	u := tracking(t)
	s := startService(u, "--service")
	s.rounds(1)
	release := make(chan struct{})
	defer close(release)
	s.mu.Lock()
	s.show = func(string) error { <-release; return nil }
	s.mu.Unlock()
	u.Git.Write("notes/.env", "TOKEN=1")
	u.Git.Write(".gitignore", "!AGENTS.md\n")
	waitFor(t, "notification", s.out, func() bool { return len(s.notes()) > 0 })
	s.rounds(1)
	u.Git.Write("notes/a", "at the last moment")
	if err := s.stop(); err != nil {
		t.Errorf("stop = %v", err)
	}
	if got := u.Saved(u.Git)["notes/a"]; got != "at the last moment" {
		t.Errorf("saved %q", got)
	}
}

func TestFailedNotificationIsTriedAgain(t *testing.T) {
	u := tracking(t)
	s := startService(u, "--service")
	s.rounds(1)
	tries := 0
	s.mu.Lock()
	s.show = func(string) error {
		if tries++; tries < 3 {
			return errors.New("no screen")
		}
		return nil
	}
	s.mu.Unlock()
	u.Git.Write("notes/.env", "TOKEN=1")
	s.want(oneHeld, oneHeld, oneHeld)
	if n := strings.Count(s.out.String(), "no screen"); n != 1 {
		t.Errorf("logged %d times:\n%s", n, s.out)
	}
}

func TestProjectsWithTheSameName(t *testing.T) {
	u := tracking(t)
	other := filepath.Join(t.TempDir(), "app")
	if err := os.Mkdir(other, 0o700); err != nil {
		t.Fatal(err)
	}
	u.Plain.Root, u.Plain.Key = other, ""
	u.Plain.Write("todo", "1")
	u.Track(u.Plain, "todo")
	s := startService(u, "--service")
	s.rounds(1)
	u.Git.Write("notes/.env", "TOKEN=1")
	s.want(oneHeld)
	s.rounds(3)
	s.want(oneHeld)
}

// What was found out about the files counts, also if saving them fails later on.
func TestNotifiesInSpiteOfAFailure(t *testing.T) {
	u := tracking(t)
	s := startService(u, "--service")
	s.rounds(1)
	// The store cannot refresh its readable copies.
	attributes := filepath.Join(u.StoreDir(), ".git", "info", "attributes")
	if err := os.Remove(attributes); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(attributes, 0o700); err != nil {
		t.Fatal(err)
	}
	u.Git.Write(".gitignore", "!AGENTS.md\n")
	u.Git.Write("notes/a", "2")
	waitFor(t, "notification", s.out, func() bool { return slices.Contains(s.notes(), visible) })
	if err := os.Remove(attributes); err != nil {
		t.Fatal(err)
	}
}

func TestNotifiesAboutEveryKindOfFailure(t *testing.T) {
	t.Run("the store is gone", func(t *testing.T) {
		u := tracking(t)
		s := startService(u, "--service")
		s.rounds(1)
		if err := os.Rename(u.StoreDir(), u.StoreDir()+"-away"); err != nil {
			t.Fatal(err)
		}
		time.Sleep(600 * time.Millisecond)
		s.wait(16 * time.Minute)
		const general = "aimd: Saving fails. Run `aimd status --all` to see why"
		waitFor(t, "notification", s.out, func() bool { return slices.Contains(s.notes(), general) })
		if err := os.Rename(u.StoreDir()+"-away", u.StoreDir()); err != nil {
			t.Fatal(err)
		}
	})
	t.Run("a file is unreadable", func(t *testing.T) {
		u := tracking(t)
		s := startService(u, "--service")
		s.rounds(1)
		if err := os.Chmod(filepath.Join(u.Git.Root, "AGENTS.md"), 0); err != nil {
			t.Fatal(err)
		}
		s.rounds(2) // after the second, the first is over
		s.wait(16 * time.Minute)
		s.want(failing)
	})
}

func TestServiceFlagsAreNotAdvertised(t *testing.T) {
	u := newUser(t)
	if out := u.ok("watch", "--help"); strings.Contains(out, "--service") || strings.Contains(out, "--log") {
		t.Errorf("help has flags for the service only:\n%s", out)
	}
}
