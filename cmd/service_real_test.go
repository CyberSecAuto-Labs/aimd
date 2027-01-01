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

// realService is a user whose aimd runs as a service of this computer.
type realService struct {
	*user
	s    *service.Service
	aimd string // a link to one of the versions next to it
}

// TestRealService uses launchd or systemd of this computer, under a name of its own. It
// takes a few minutes, because the service has its usual times.
func TestRealService(t *testing.T) {
	if os.Getenv("AIMD_SERVICE_TEST") == "" {
		t.Skip("set AIMD_SERVICE_TEST=1 to start a real service on this computer")
	}
	r := newReal(t)
	r.use("1")
	r.Git.Write("AGENTS.md", "before the start")
	wantText(t, r.runs("service", "start"), "in the background now")
	r.wait("save on start", 20*time.Second, func() bool { return r.pushed() == "before the start" })
	wantText(t, r.runs("service", "status"), "✓", "version 1")
	first := r.ready()

	// Killed, it comes back and catches up.
	if err := syscall.Kill(first, syscall.SIGKILL); err != nil {
		t.Fatal(err)
	}
	r.Git.Write("AGENTS.md", "while it was gone")
	r.wait("new process after a kill", 40*time.Second, func() bool { p := r.ready(); return p != 0 && p != first })
	r.wait("save after a kill", 30*time.Second, func() bool { return r.pushed() == "while it was gone" })
	second := r.ready()
	r.fillLog()

	// The usual minute after an edit, and meanwhile an upgrade.
	r.use("2")
	r.Git.Write("AGENTS.md", "an ordinary edit")
	r.wait("save after an edit", 100*time.Second, func() bool { return r.pushed() == "an ordinary edit" })
	r.wait("new version", 180*time.Second, func() bool { p := r.ready(); return p != 0 && p != second })
	wantText(t, r.runs("service", "status"), "version 2")
	r.logIsSmall()

	r.Git.Write("AGENTS.md", "right before the stop")
	time.Sleep(time.Second) // for the system to tell the watcher
	wantText(t, r.runs("service", "stop"), "✓ The service is off")
	if got := r.pushed(); got != "right before the stop" {
		t.Errorf("the last edit was not pushed: %q; log:\n%s", got, serviceLog(r.s))
	}
	if st, err := r.s.State(); err != nil || st != (service.State{}) {
		t.Errorf("left behind: %+v, %v", st, err)
	}
}

// newReal builds two versions of aimd in a folder with a difficult name.
func newReal(t *testing.T) *realService {
	t.Helper()
	source, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	u := tracking(t)
	name := `b in & %h $HOME <é>`
	if runtime.GOOS == "darwin" {
		name += `"q"` // systemd does not run that
	}
	bin := filepath.Join(t.TempDir(), name)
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
	t.Setenv("PATH", bin+":"+os.Getenv("PATH"))
	s, err := service.For(u.Home)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := s.Stop(); err != nil {
			t.Errorf("the service %s is still there: %v", s.Name(), err)
		}
	})
	return &realService{u, s, filepath.Join(bin, "aimd")}
}

func (r *realService) use(version string) {
	r.t.Helper()
	if err := os.Symlink(version, r.aimd+".new"); err != nil {
		r.t.Fatal(err)
	}
	if err := os.Rename(r.aimd+".new", r.aimd); err != nil {
		r.t.Fatal(err)
	}
}

func (r *realService) runs(args ...string) string {
	r.t.Helper()
	out, err := exec.Command(r.aimd, args...).CombinedOutput()
	if err != nil {
		r.t.Fatalf("aimd %s: %v\n%s\nlog:\n%s", strings.Join(args, " "), err, out, serviceLog(r.s))
	}
	return string(out)
}

func (r *realService) pushed() string {
	return testkit.BranchFiles(r.t, r.Remote, r.Git.Key)["AGENTS.md"]
}

func (r *realService) wait(what string, limit time.Duration, done func() bool) {
	r.t.Helper()
	for start := time.Now(); !done(); time.Sleep(200 * time.Millisecond) {
		if time.Since(start) > limit {
			if st, err := r.s.State(); err == nil && st.PID != 0 {
				_ = syscall.Kill(st.PID, syscall.SIGQUIT) // it writes down what it was doing
				time.Sleep(time.Second)
			}
			r.t.Fatalf("no %s after %v; log:\n%s", what, limit, serviceLog(r.s))
		}
	}
}

// ready returns the process that watches, or 0.
func (r *realService) ready() int {
	st, err := r.s.State()
	now, err2 := home.LoadRunning(r.Home)
	if err != nil || err2 != nil || now.PID != st.PID {
		return 0
	}
	return st.PID
}

// fillLog writes to the log from outside, as launchd does.
func (r *realService) fillLog() {
	r.t.Helper()
	if r.s.LogPath() == "" {
		return
	}
	f, err := os.OpenFile(r.s.LogPath(), os.O_APPEND|os.O_WRONLY, 0)
	if err != nil {
		r.t.Fatal(err)
	}
	defer func() { _ = f.Close() }()
	if _, err := f.WriteString(strings.Repeat("x\n", 1<<19+1)); err != nil {
		r.t.Fatal(err)
	}
}

func (r *realService) logIsSmall() {
	r.t.Helper()
	if r.s.LogPath() == "" {
		return
	}
	fi, err := os.Stat(r.s.LogPath())
	if err != nil {
		r.t.Fatal(err)
	}
	b, err := os.ReadFile(r.s.LogPath())
	if err != nil || fi.Size() > 10_000 || strings.Contains(string(b), "\x00") || fi.Mode().Perm() != 0o600 {
		r.t.Errorf("the log has %d bytes, %v, %v:\n%.500q", fi.Size(), fi.Mode(), err, b)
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
