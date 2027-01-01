package cmd_test

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/CyberSecAuto-Labs/aimd/internal/home"
)

const allFailing = "aimd: Saving fails. Run `aimd status --all` to see why"

func (s *background) says(what string) func() bool {
	return func() bool { return strings.Contains(s.out.String(), what) }
}

// A program that knows the flags of the service may still not be able to work here.
func TestUpgradeThatCannotWatch(t *testing.T) {
	u := tracking(t)
	link := filepath.Join(t.TempDir(), "aimd")
	install(t, link, "1", "echo aimd 1")
	s := startServiceWith(u, link)
	s.rounds(1)
	install(t, link, "2", `case "$*" in *--help*) echo aimd;; *) echo "no such store" >&2; exit 1;; esac`)
	waitFor(t, "refusal", s.out, s.says("does not start"))
	s.rounds(1)
	if s.says("starting that one")() {
		t.Errorf("it ended for a version that cannot go on:\n%s", s.out)
	}
}

// Going back to a version without the check is an upgrade like any other.
func TestReplacementWithoutTheCheck(t *testing.T) {
	u := tracking(t)
	link := filepath.Join(t.TempDir(), "aimd")
	install(t, link, "1", "echo aimd 1")
	s := startServiceWith(u, link)
	s.rounds(1)
	install(t, link, "2", `case "$*" in *--help*) echo aimd;; *) echo "Error: unknown flag: --check" >&2; exit 1;; esac`)
	waitFor(t, "end", s.out, s.says("starting that one"))
}

func TestUpgradeThatFailsOnce(t *testing.T) {
	u := tracking(t)
	link := filepath.Join(t.TempDir(), "aimd")
	install(t, link, "1", "echo aimd 1")
	s := startServiceWith(u, link)
	s.rounds(1)
	install(t, link, "2", `[ -f "`+link+`.ready" ] || exit 1; echo aimd 2`)
	waitFor(t, "refusal", s.out, s.says("does not start"))
	if err := os.WriteFile(link+".ready", nil, 0o600); err != nil {
		t.Fatal(err)
	}
	waitFor(t, "end", s.out, s.says("starting that one"))
	if n := strings.Count(s.out.String(), "does not start"); n != 1 {
		t.Errorf("it said so %d times:\n%s", n, s.out)
	}
}

func TestCheckBeforeAnUpgrade(t *testing.T) {
	u := tracking(t)
	wantText(t, u.ok("watch", "--service", "--check"), "aimd can watch")
	if now, err := home.LoadRunning(u.Home); err != nil || now.PID != 0 {
		t.Errorf("a check wrote %+v, %v", now, err)
	}
	if err := os.WriteFile(filepath.Join(u.Home, "record.json"), []byte("{"), 0o600); err != nil {
		t.Fatal(err)
	}
	if out, err := u.run("watch", "--service", "--check"); err == nil {
		t.Errorf("it can watch without a list of projects:\n%s", out)
	}
}

func TestStopTellsAboutUnreadableFiles(t *testing.T) {
	u := tracking(t)
	s := startService(u, "--service")
	s.rounds(1)
	u.Git.Write("AGENTS.md", "the last edit")
	full := filepath.Join(u.Git.Root, "AGENTS.md")
	if err := os.Chmod(full, 0); err != nil {
		t.Fatal(err)
	}
	if _, err := os.ReadFile(full); err == nil {
		t.Skip("this user can read everything")
	}
	if err := s.stop(); err == nil {
		t.Error("it stopped as if all were saved")
	}
	if now, err := home.LoadRunning(u.Home); err != nil || !strings.Contains(now.Unsaved, "app") {
		t.Errorf("the service wrote %+v, %v", now, err)
	}
}

// What could not be read once is no problem any more when it was saved since.
func TestStopAfterAFileIsReadableAgain(t *testing.T) {
	u := tracking(t)
	s := startService(u, "--service")
	s.rounds(1)
	full := filepath.Join(u.Git.Root, "AGENTS.md")
	if err := os.Chmod(full, 0); err != nil {
		t.Fatal(err)
	}
	s.rounds(1)
	if err := os.Chmod(full, 0o600); err != nil {
		t.Fatal(err)
	}
	s.rounds(1)
	if err := s.stop(); err != nil {
		t.Error(err)
	}
}

func TestServiceWithADamagedConfig(t *testing.T) {
	u, _, s := withManager(t)
	u.ok("service", "start")
	if err := os.WriteFile(filepath.Join(u.Home, "config"), []byte("{"), 0o600); err != nil {
		t.Fatal(err)
	}
	wantText(t, u.ok("service", "status"), "✓ aimd saves your projects")
	wantText(t, u.ok("service", "stop"), "✓ The service is off")
	u.started(t, s, false)
	if out, err := u.run("save", "--all"); err == nil {
		t.Errorf("it saved without a config:\n%s", out)
	}
}

func TestNotifiesAboutALostRecord(t *testing.T) {
	u := tracking(t)
	s := startService(u, "--service")
	s.rounds(1)
	if err := os.Remove(filepath.Join(u.Home, "record.json")); err != nil {
		t.Fatal(err)
	}
	waitFor(t, "word about the record", s.out, s.says("aimd relocate"))
	u.Git.Write("AGENTS.md", "not saved")
	waitFor(t, "notification", s.out, func() bool {
		s.wait(time.Minute)
		return len(s.notes()) > 0
	})
	if got := s.notes()[0]; got != allFailing && got != failing {
		t.Errorf("notification = %q", got)
	}
	if err := s.stop(); err == nil {
		t.Error("it stopped as if all were saved")
	}
}

// On a new machine, the projects of the others are not lost.
func TestNoProjectOnThisMachineYet(t *testing.T) {
	u := tracking(t)
	t.Setenv("AIMD_HOME", filepath.Join(t.TempDir(), "other"))
	u.ok("init", u.Remote)
	wantText(t, u.ok("watch", "--service", "--check"), "aimd can watch")
	s := startService(u, "--service")
	time.Sleep(600 * time.Millisecond)
	if err := s.stop(); err != nil || s.says("gone")() {
		t.Errorf("stop = %v, log:\n%s", err, s.out)
	}
}

func TestServiceWithoutAListOfProjects(t *testing.T) {
	u, _, _ := withManager(t)
	u.ok("service", "start")
	record := filepath.Join(u.Home, "record.json")
	good, err := os.ReadFile(record)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(record, []byte("{"), 0o600); err != nil {
		t.Fatal(err)
	}
	s := startService(u, "--service")
	problem := func(want bool) func() bool {
		return func() bool {
			now, err := home.LoadRunning(u.Home)
			return err == nil && now.PID == os.Getpid() && (now.Problem != "") == want
		}
	}
	waitFor(t, "word about the problem", s.out, problem(true))
	now, err := home.LoadRunning(u.Home)
	if err != nil {
		t.Fatal(err)
	}
	now.PID = 4242 // of the stand-in
	if err := now.Save(u.Home); err != nil {
		t.Fatal(err)
	}
	if out := u.ok("service", "status"); !strings.Contains(out, "✗") || !strings.Contains(out, "record.json") || strings.Contains(out, "✓") {
		t.Errorf("status:\n%s", out)
	}
	if out, _ := u.run("doctor"); !strings.Contains(out, "the background service runs, but cannot save") {
		t.Errorf("doctor:\n%s", out)
	}
	if err := s.stop(); err == nil {
		t.Error("it stopped as if all were saved")
	}
	if now, err := home.LoadRunning(u.Home); err != nil || now.Unsaved == "" {
		t.Errorf("the service wrote %+v, %v", now, err)
	}

	again := startService(u, "--service")
	waitFor(t, "word about the problem", again.out, problem(true))
	if err := os.WriteFile(record, good, 0o600); err != nil {
		t.Fatal(err)
	}
	waitFor(t, "end of the problem", again.out, problem(false))
}

func TestPushesAfterTheLastProjectIsGone(t *testing.T) {
	u := tracking(t)
	away := u.Remote + "-away"
	if err := os.Rename(u.Remote, away); err != nil {
		t.Fatal(err)
	}
	u.ok("remove", "--yes")
	s := startService(u, "--service")
	time.Sleep(400 * time.Millisecond)
	if got := s.notes(); len(got) > 0 {
		t.Errorf("at once: %q", got)
	}
	s.wait(25 * time.Hour)
	waitFor(t, "notification", s.out, func() bool { return len(s.notes()) > 0 })
	if err := os.Rename(away, u.Remote); err != nil {
		t.Fatal(err)
	}
	s.pushed()
	if got := s.notes(); len(got) != 1 || got[0] != waiting {
		t.Errorf("notifications = %q", got)
	}
	if err := s.stop(); err != nil {
		t.Error(err)
	}
}
