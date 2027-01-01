package cmd_test

import (
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/CyberSecAuto-Labs/aimd/internal/home"
	"github.com/CyberSecAuto-Labs/aimd/internal/service"
	"github.com/CyberSecAuto-Labs/aimd/internal/testkit"
)

// TestRealService uses launchd or systemd of this computer, under a name of its own. It
// takes a few minutes, because the service has its usual times.
func TestRealService(t *testing.T) {
	if os.Getenv("AIMD_SERVICE_TEST") == "" {
		t.Skip("set AIMD_SERVICE_TEST=1 to start a real service on this computer")
	}
	source, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	u := tracking(t)
	bin := filepath.Join(t.TempDir(), `b in & "q" %h $HOME <é>`)
	if err := os.Mkdir(bin, 0o700); err != nil {
		t.Fatal(err)
	}
	for _, v := range []string{"1", "2"} {
		build := exec.Command("go", "build", "-ldflags=-X main.version="+v, "-o", filepath.Join(bin, v), "..")
		build.Dir = source
		if out, err := build.CombinedOutput(); err != nil {
			t.Fatalf("building: %v\n%s", err, out)
		}
	}
	// systemd only looks into the home folder it was started with.
	if runtime.GOOS == "darwin" {
		t.Setenv("HOME", t.TempDir())
	}
	aimd := filepath.Join(bin, "aimd")
	use := func(version string) {
		t.Helper()
		if err := os.Symlink(version, aimd+".new"); err != nil {
			t.Fatal(err)
		}
		if err := os.Rename(aimd+".new", aimd); err != nil {
			t.Fatal(err)
		}
	}
	use("1")
	t.Setenv("PATH", bin+":"+os.Getenv("PATH"))
	s, err := service.For(u.Home)
	if err != nil {
		t.Fatal(err)
	}
	run := func(args ...string) string {
		t.Helper()
		out, err := exec.Command(aimd, args...).CombinedOutput()
		if err != nil {
			t.Fatalf("aimd %s: %v\n%s\nlog:\n%s", strings.Join(args, " "), err, out, serviceLog(s))
		}
		return string(out)
	}
	t.Cleanup(func() {
		if err := s.Stop(); err != nil {
			t.Errorf("the service %s is still there: %v", s.Name(), err)
		}
	})
	pushed := func() string { return testkit.BranchFiles(t, u.Remote, u.Git.Key)["AGENTS.md"] }
	wait := func(what string, limit time.Duration, done func() bool) {
		t.Helper()
		for start := time.Now(); !done(); time.Sleep(200 * time.Millisecond) {
			if time.Since(start) > limit {
				if st, err := s.State(); err == nil && st.PID != 0 {
					_ = syscall.Kill(st.PID, syscall.SIGQUIT) // it writes down what it was doing
					time.Sleep(time.Second)
				}
				t.Fatalf("no %s after %v; log:\n%s", what, limit, serviceLog(s))
			}
		}
	}
	ready := func() int {
		st, err := s.State()
		now, err2 := home.LoadRunning(u.Home)
		if err != nil || err2 != nil || now.PID != st.PID {
			return 0
		}
		return st.PID
	}

	u.Git.Write("AGENTS.md", "before the start")
	wantText(t, run("service", "start"), "in the background now")
	wait("save on start", 20*time.Second, func() bool { return pushed() == "before the start" })
	wantText(t, run("service", "status"), "✓", "version 1")
	first := ready()

	// Killed, it comes back and catches up.
	if err := syscall.Kill(first, syscall.SIGKILL); err != nil {
		t.Fatal(err)
	}
	u.Git.Write("AGENTS.md", "while it was gone")
	wait("new process after a kill", 40*time.Second, func() bool { p := ready(); return p != 0 && p != first })
	wait("save after a kill", 20*time.Second, func() bool { return pushed() == "while it was gone" })
	second := ready()

	// Somebody writes to the log's file from outside, as launchd does, after aimd emptied it.
	if s.LogPath() != "" {
		f, err := os.OpenFile(s.LogPath(), os.O_APPEND|os.O_WRONLY, 0)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := f.WriteString(strings.Repeat("x\n", 1<<19+1)); err != nil {
			t.Fatal(err)
		}
		_ = f.Close()
	}

	// The usual minute after an edit, and meanwhile an upgrade.
	use("2")
	u.Git.Write("AGENTS.md", "an ordinary edit")
	wait("save after an edit", 100*time.Second, func() bool { return pushed() == "an ordinary edit" })
	wait("new version", 180*time.Second, func() bool { p := ready(); return p != 0 && p != second })
	wantText(t, run("service", "status"), "version 2")
	if s.LogPath() != "" {
		fi, err := os.Stat(s.LogPath())
		b, _ := os.ReadFile(s.LogPath())
		if err != nil || fi.Size() > 10_000 || strings.Contains(string(b), "\x00") || fi.Mode().Perm() != 0o600 {
			t.Errorf("the log has %d bytes, %v, %v:\n%.500q", fi.Size(), fi.Mode(), err, b)
		}
	}

	u.Git.Write("AGENTS.md", "right before the stop")
	time.Sleep(time.Second) // for the system to tell the watcher
	wantText(t, run("service", "stop"), "✓ The service is off")
	if got := pushed(); got != "right before the stop" {
		t.Errorf("the last edit was not pushed: %q; log:\n%s", got, serviceLog(s))
	}
	if st, err := s.State(); err != nil || st != (service.State{}) {
		t.Errorf("left behind: %+v, %v", st, err)
	}
}

func serviceLog(s *service.Service) string {
	if s.LogPath() != "" {
		b, _ := os.ReadFile(s.LogPath())
		return string(b[max(0, len(b)-20000):])
	}
	b, _ := exec.Command("journalctl", "--user", "-u", s.Name(), "-n", "300", "--no-pager").CombinedOutput()
	return string(b)
}
