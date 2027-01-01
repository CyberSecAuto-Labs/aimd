package cmd_test

import (
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/CyberSecAuto-Labs/aimd/internal/home"
	"github.com/CyberSecAuto-Labs/aimd/internal/service"
	"github.com/CyberSecAuto-Labs/aimd/internal/testkit"
)

// The stand-ins behave like launchctl and systemctl, with a program that says at once
// that it is ready. With the file "broken", it ends at once instead.
const fakeManagers = `#!/bin/sh
cd '%DIR%'; echo "$(basename "$0") $*" >>calls
up() { touch on; [ -f broken ] || echo '{"pid":4242,"version":"9.9"}' >"$AIMD_HOME/service.json"; }
case "$*" in
bootstrap*|"--user restart"*) up;;
bootout*|"--user disable"*) rm -f on;;
print*) [ -f on ] || exit 113; printf 'x = {\n'; [ -f broken ] || printf '\tpid = 4242\n'; printf '}\n';;
"--user show"*) if [ -f on ] && [ ! -f broken ]; then echo 4242; else echo 0; fi;;
"--user is-enabled"*) [ -f on ];;
esac
`

// withManager is a user on a computer with a service manager of its own.
func withManager(t *testing.T) (u *user, dir string, s *service.Service) {
	t.Helper()
	if runtime.GOOS != "darwin" && runtime.GOOS != "linux" {
		t.Skip("no service here")
	}
	u = tracking(t)
	dir = t.TempDir()
	u.program = filepath.Join(dir, "aimd")
	if err := os.WriteFile(u.program, nil, 0o700); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"launchctl", "systemctl"} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(strings.ReplaceAll(fakeManagers, "%DIR%", dir)), 0o700); err != nil {
			t.Fatal(err)
		}
	}
	t.Setenv("PATH", dir+":"+os.Getenv("PATH"))
	t.Setenv("HOME", t.TempDir())
	t.Setenv("XDG_CONFIG_HOME", "")
	s, err := service.For(u.Home)
	if err != nil {
		t.Fatal(err)
	}
	return u, dir, s
}

func (u *user) started(t *testing.T, s *service.Service, want bool) {
	t.Helper()
	st, err := s.State()
	if err != nil || st.Running != want || st.Installed != want {
		t.Fatalf("state = %+v, %v; want running = %v", st, err, want)
	}
}

// `go run` deletes the program when it ends.
func TestServiceNeedsAnInstalledAimd(t *testing.T) {
	u, _, s := withManager(t)
	u.program = ""
	if exe, err := os.Executable(); err != nil || !strings.Contains(exe, "/go-build") {
		t.Skip("these tests were built to stay")
	}
	if out, err := u.run("service", "start"); err == nil || !strings.Contains(err.Error(), "install it first") {
		t.Errorf("start = %v\n%s", err, out)
	}
	u.started(t, s, false)
}

func TestServiceCommands(t *testing.T) {
	u, _, s := withManager(t)
	wantText(t, u.ok("service", "status"), "off")
	wantLines(t, u.ok("service", "stop"), "The service is off already")

	out := u.ok("service", "start", "--dry-run")
	wantText(t, out, "Would write "+s.Path(), "watch", "--service", u.Home, "Nothing was changed")
	u.started(t, s, false)

	for range 2 {
		wantText(t, u.ok("service", "start"), "✓ aimd saves your projects in the background now, and after every login", "log: ")
		u.started(t, s, true)
	}
	wantText(t, u.ok("service", "status"), "✓ aimd saves your projects in the background, version 9.9", "log: ")
	wantText(t, u.ok("service", "stop", "--dry-run"), "Would stop")
	u.started(t, s, true)
	wantText(t, u.ok("service", "stop"), "✓ The service is off")
	u.started(t, s, false)
	wantText(t, u.ok("service", "status"), "off")
	if _, err := os.Stat(filepath.Join(u.Home, "service.json")); err == nil {
		t.Error("service.json is still there")
	}
}

func TestServiceKeepsTheSetup(t *testing.T) {
	u, _, s := withManager(t)
	u.ok("service", "start")
	b, err := os.ReadFile(s.Path())
	if err != nil {
		t.Fatal(err)
	}
	wantText(t, string(b), u.Home, os.Getenv("PATH"))
	if strings.Contains(string(b), "--store") {
		t.Errorf("it has --store, although that is the usual one:\n%s", b)
	}
	other := filepath.Join(t.TempDir(), "elsewhere")
	if err := os.Rename(u.StoreDir(), other); err != nil {
		t.Fatal(err)
	}
	u.ok("service", "start", "--store", other)
	if b, err = os.ReadFile(s.Path()); err != nil {
		t.Fatal(err)
	}
	wantText(t, string(b), "--store", other)
}

func TestServiceThatDoesNotRun(t *testing.T) {
	u, dir, s := withManager(t)
	if err := os.WriteFile(filepath.Join(dir, "broken"), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if s.LogPath() != "" {
		if err := os.MkdirAll(filepath.Dir(s.LogPath()), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(s.LogPath(), []byte("one\nError: the disk is full\n"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	_, err := u.run("service", "start")
	if err == nil || !strings.Contains(err.Error(), "off again") {
		t.Errorf("start = %v", err)
	}
	if s.LogPath() != "" && (err == nil || !strings.Contains(err.Error(), "the disk is full")) {
		t.Errorf("the reason is missing: %v", err)
	}
	u.started(t, s, false)
}

func TestServiceOfSomebodyElse(t *testing.T) {
	u, _, s := withManager(t)
	if err := os.MkdirAll(filepath.Dir(s.Path()), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(s.Path(), []byte("mine"), 0o600); err != nil {
		t.Fatal(err)
	}
	same := func() {
		t.Helper()
		if b, err := os.ReadFile(s.Path()); err != nil || string(b) != "mine" {
			t.Errorf("the file has %q, %v", b, err)
		}
	}
	for _, c := range []string{"start", "stop"} {
		if _, err := u.run("service", c); err == nil {
			t.Errorf("%s did not ask", c)
		}
		same()
		if out, err := u.answer("n\n", "service", c); err != nil || !strings.Contains(out, "not written by aimd") {
			t.Errorf("%s = %v\n%s", c, err, out)
		}
		same()
	}
	u.ok("service", "start", "--yes")
	u.started(t, s, true)
}

func TestServiceBeforeInit(t *testing.T) {
	u, _, s := withManager(t)
	if err := os.Rename(u.Home, u.Home+"-away"); err != nil {
		t.Fatal(err)
	}
	if _, err := u.run("service", "start"); err == nil || !strings.Contains(err.Error(), "aimd init") {
		t.Errorf("start = %v", err)
	}
	u.started(t, s, false)
}

// What can be known before the start is said then, and a service that runs goes on.
func TestServiceStartLooksFirst(t *testing.T) {
	u, _, s := withManager(t)
	record := filepath.Join(u.Home, "record.json")
	good, err := os.ReadFile(record)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(record, []byte("{"), 0o600); err != nil {
		t.Fatal(err)
	}
	out, err := u.run("service", "start")
	mustNotWork(t, out, err, "record.json")
	u.started(t, s, false)
	if err := os.WriteFile(record, good, 0o600); err != nil {
		t.Fatal(err)
	}
	u.ok("service", "start")
	path := os.Getenv("PATH")
	t.Setenv("PATH", path+":/a\nb")
	out, err = u.run("service", "start")
	mustNotWork(t, out, err, "not text")
	t.Setenv("PATH", path)
	wantText(t, u.ok("service", "status"), "✓ aimd saves your projects in the background")
}

// The system can have an AIMD_HOME of its own, for another store.
func TestServiceNamesItsFolder(t *testing.T) {
	u, _, _ := withManager(t)
	usual := filepath.Join(os.Getenv("HOME"), ".aimd")
	if err := os.Rename(u.Home, usual); err != nil {
		t.Fatal(err)
	}
	t.Setenv("AIMD_HOME", "")
	wantText(t, u.ok("service", "start", "--dry-run"), "AIMD_HOME", usual)
}

func TestStopTellsThatTheLastSaveFailed(t *testing.T) {
	u, _, s := withManager(t)
	u.ok("service", "start")
	b := startService(u, "--service")
	b.rounds(1)
	store := &testkit.Folder{T: t, Root: u.StoreDir()}
	store.Write(".git/refs/heads/main.lock/x", "")
	u.Git.Write("AGENTS.md", "the last edit")
	if err := b.stop(); err == nil {
		t.Fatal("the last save worked")
	}
	wantText(t, u.ok("service", "stop"), "✓ The service is off", "⚠ Its last save failed", "aimd save --all")
	u.started(t, s, false)
}

func TestReadyIsWrittenOnlyByTheService(t *testing.T) {
	u := tracking(t)
	startService(u).rounds(1)
	if now, err := home.LoadRunning(u.Home); err != nil || now.PID != 0 {
		t.Errorf("a terminal wrote %+v, %v", now, err)
	}
	startService(u, "--service").rounds(1)
	if now, err := home.LoadRunning(u.Home); err != nil || now.PID != os.Getpid() {
		t.Errorf("the service wrote %+v, %v", now, err)
	}
}

// install puts a program where the service expects aimd, as a package manager does: a
// link to the folder of one version.
func install(t *testing.T, link, version, script string) {
	t.Helper()
	target := filepath.Join(filepath.Dir(link), version)
	if err := os.WriteFile(target, []byte("#!/bin/sh\n"+script+"\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(target, link+".new"); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(link+".new", link); err != nil {
		t.Fatal(err)
	}
}

func TestNewVersionTakesOver(t *testing.T) {
	u := tracking(t)
	link := filepath.Join(t.TempDir(), "aimd")
	install(t, link, "1", "echo aimd 1")
	s := startServiceWith(u, link)
	s.rounds(1)
	time.Sleep(300 * time.Millisecond)
	ended := func() bool { return strings.Contains(s.out.String(), "starting that one") }
	if ended() {
		t.Fatalf("it ended without a reason:\n%s", s.out)
	}

	// In the middle of an upgrade there is nothing, and then something broken.
	if err := os.Remove(link); err != nil {
		t.Fatal(err)
	}
	time.Sleep(300 * time.Millisecond)
	install(t, link, "2", "exit 1")
	waitFor(t, "word about the broken one", s.out, func() bool { return strings.Contains(s.out.String(), "does not start") })
	install(t, link, "3", "echo something else")
	waitFor(t, "word about the other one", s.out, func() bool { return strings.Count(s.out.String(), "does not start") == 2 })
	s.rounds(1)
	if n := strings.Count(s.out.String(), "does not start"); ended() || n != 2 {
		t.Fatalf("it was replaced by something broken, or said so %d times:\n%s", n, s.out)
	}

	u.Git.Write("AGENTS.md", "just before")
	install(t, link, "4", "echo aimd 4")
	waitFor(t, "end", s.out, func() bool { return strings.Contains(s.out.String(), "stopped") })
	if !ended() {
		t.Errorf("it does not say why:\n%s", s.out)
	}
	if got := u.Saved(u.Git)["AGENTS.md"]; got != "just before" {
		t.Errorf("the last edit was not saved: %q", got)
	}
}

func TestUpgradesThatTakeTheirTime(t *testing.T) {
	ended := func(s *background) bool { return strings.Contains(s.out.String(), "starting that one") }
	refused := func(s *background) func() bool {
		return func() bool { return strings.Contains(s.out.String(), "does not start") }
	}
	start := func(t *testing.T, version string) (*background, string) {
		t.Helper()
		u := tracking(t)
		link := filepath.Join(t.TempDir(), "aimd")
		if version != "" {
			install(t, link, version, "echo aimd "+version)
		}
		s := startServiceWith(u, link)
		s.rounds(1)
		return s, link
	}
	t.Run("one that cannot be a service", func(t *testing.T) {
		s, link := start(t, "1")
		install(t, link, "0", `case "$*" in *--service*) echo "aimd: unknown flag" >&2; exit 1;; esac; echo aimd 0`)
		waitFor(t, "refusal", s.out, refused(s))
		s.rounds(1)
		if ended(s) {
			t.Errorf("it ended for a version that cannot go on:\n%s", s.out)
		}
	})
	t.Run("gone again after it was tried", func(t *testing.T) {
		s, link := start(t, "1")
		install(t, link, "2", `rm "`+link+`"; echo aimd 2`)
		waitFor(t, "try", s.out, func() bool { _, err := os.Lstat(link); return err != nil })
		s.rounds(2)
		if ended(s) {
			t.Errorf("it ended, and there is nothing to start:\n%s", s.out)
		}
	})
	t.Run("allowed to run later", func(t *testing.T) {
		s, link := start(t, "1")
		install(t, link, "2", "echo aimd 2")
		if err := os.Chmod(link, 0o600); err != nil {
			t.Fatal(err)
		}
		waitFor(t, "refusal", s.out, refused(s))
		if err := os.Chmod(link, 0o700); err != nil {
			t.Fatal(err)
		}
		waitFor(t, "end", s.out, func() bool { return ended(s) })
	})
	t.Run("missing at the start", func(t *testing.T) {
		s, link := start(t, "")
		install(t, link, "2", "echo aimd 2")
		waitFor(t, "end", s.out, func() bool { return ended(s) })
	})
}

// A terminal is the user's own. It goes on with the version they started.
func TestTerminalIsNotReplaced(t *testing.T) {
	u := tracking(t)
	link := filepath.Join(t.TempDir(), "aimd")
	install(t, link, "1", "echo aimd 1")
	s := startServiceWith(u, link, "--color=never")
	s.rounds(1)
	install(t, link, "2", "echo aimd 2")
	time.Sleep(400 * time.Millisecond)
	s.rounds(1)
}

func TestResetStopsTheService(t *testing.T) {
	u, _, s := withManager(t)
	u.ok("service", "start")
	wantText(t, u.ok("reset", "--dry-run"), "Would stop the background service")
	out, err := u.answer("n\n", "reset")
	if err != nil {
		t.Fatal(err)
	}
	wantText(t, out, "Forget 1 project on this machine, and stop the background service?", "Nothing was changed")
	if strings.Count(out, "?") != 2 { // the mark in front, and the question
		t.Errorf("more than one question:\n%s", out)
	}
	u.started(t, s, true)
	gitAdds(t, u, "src/main.go")

	out, err = u.answer("y\n", "reset")
	if err != nil {
		t.Fatalf("reset: %v\n%s", err, out)
	}
	wantText(t, out, "✓ The background service is off", "✓ Forgot 1 project")
	u.started(t, s, false)
	gitAdds(t, u, "AGENTS.md", "notes/a", "notes/b", "src/main.go")
}

// saveOnStop makes the service save something when it is told to stop, as the real one
// does.
func saveOnStop(t *testing.T, u *user, dir string) {
	t.Helper()
	line := "bootout*|\"--user disable\"*) rm -f on;;"
	git := "env -u GIT_DIR -u GIT_WORK_TREE -u GIT_INDEX_FILE git -C '" + u.StoreDir() + "' commit -q --allow-empty -m 'save\n\nAimd-Verb: save\nAimd-Machine: laptop'"
	for _, name := range []string{"launchctl", "systemctl"} {
		p := filepath.Join(dir, name)
		b, err := os.ReadFile(p)
		if err != nil || !strings.Contains(string(b), line) {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(strings.Replace(string(b), line, "bootout*|\"--user disable\"*) rm -f on; "+git+";;", 1)), 0o700); err != nil {
			t.Fatal(err)
		}
	}
}

func TestResetAfterTheLastSaveOfTheService(t *testing.T) {
	u, dir, s := withManager(t)
	saveOnStop(t, u, dir)
	u.ok("service", "start")
	// Nothing is emptied that the user was not told about.
	out, err := u.answer(u.Remote+"\n", "reset", "--remote")
	mustNotWork(t, out, err)
	wantText(t, out, "It also stops the background service", "✓ The background service is off")
	if len(testkit.BranchFiles(t, u.Remote, u.Git.Key)) == 0 {
		t.Error("the private repository was emptied")
	}
	u.started(t, s, false)

	u.ok("service", "start")
	before := testkit.Git(t, u.StoreDir(), "rev-parse", "main")
	wantText(t, u.ok("reset", "--yes"), "✓ The background service is off", "✓ Forgot 1 project")
	if testkit.Git(t, u.StoreDir(), "rev-parse", "main") == before {
		t.Error("the service saved nothing, so this shows nothing")
	}
}

// A yes is about what was there when the question was asked.
func TestResetWhenTheServiceChangedMeanwhile(t *testing.T) {
	t.Run("another tracked file", func(t *testing.T) {
		u, _, _ := withManager(t)
		u.ok("service", "start")
		out, err := u.answerAfter(func() {
			u.Git.Write("private.txt", "1")
			u.Track(u.Git, "private.txt")
		}, "y\n", "reset")
		mustNotWork(t, out, err)
		wantText(t, out, "`aimd service start` turns it on again")
		gitAdds(t, u, "src/main.go")
	})
	t.Run("another definition", func(t *testing.T) {
		u, _, s := withManager(t)
		u.ok("service", "start")
		out, err := u.answerAfter(func() {
			if err := os.WriteFile(s.Path(), []byte("mine"), 0o600); err != nil {
				t.Error(err)
			}
		}, "y\n", "reset")
		mustNotWork(t, out, err, "was not written by aimd")
		if b, err := os.ReadFile(s.Path()); err != nil || string(b) != "mine" {
			t.Errorf("the definition is %q, %v", b, err)
		}
		gitAdds(t, u, "src/main.go")
	})
}

// Its files would not be saved by anything afterwards.
func TestResetAfterAFailedLastSave(t *testing.T) {
	u, _, s := withManager(t)
	u.ok("service", "start")
	failed := home.Running{PID: 4242, Unsaved: "no space"}
	if err := failed.Save(u.Home); err != nil {
		t.Fatal(err)
	}
	out, err := u.run("reset", "--yes")
	mustNotWork(t, out, err, "no space", "aimd save --all")
	u.started(t, s, false)
	gitAdds(t, u, "src/main.go")
	u.ok("save", "--all")
	wantText(t, u.ok("reset", "--yes"), "✓ Forgot 1 project")
}

func TestResetWithoutProjects(t *testing.T) {
	u, _, s := withManager(t)
	u.ok("remove", "--yes")
	u.ok("service", "start")
	out := u.ok("reset", "--dry-run")
	wantText(t, out, "Would stop the background service")
	if strings.Contains(out, "0 projects") {
		t.Errorf("out:\n%s", out)
	}
	out, err := u.answer("y\n", "reset")
	if err != nil {
		t.Fatal(err)
	}
	wantText(t, out, "Stop the background service?", "✓ The background service is off", "nothing to forget")
	u.started(t, s, false)
}

func TestResetWithATerminalAsWell(t *testing.T) {
	u, _, s := withManager(t)
	u.ok("service", "start")
	testkit.HoldWatch(t, u.StoreDir())
	out, err := u.run("reset", "--yes")
	if err == nil || !strings.Contains(err.Error(), "`aimd watch` is running") {
		t.Errorf("reset = %v", err)
	}
	wantText(t, out, "The background service is off. `aimd service start` turns it on again")
	u.started(t, s, false)
	gitAdds(t, u, "src/main.go")
}

func TestResetAndAnUnusualService(t *testing.T) {
	u, dir, s := withManager(t)
	// It runs, but its definition is gone.
	u.ok("service", "start")
	if err := os.Remove(s.Path()); err != nil {
		t.Fatal(err)
	}
	wantText(t, u.ok("reset", "--dry-run"), "Would stop the background service")
	// Somebody else wrote it: nothing is asked, and nothing changes.
	if err := os.WriteFile(s.Path(), []byte("mine"), 0o600); err != nil {
		t.Fatal(err)
	}
	out, err := u.answer("y\n", "reset")
	mustNotWork(t, out, err, s.Path()+" was not written by aimd", "aimd service stop")
	if b, err := os.ReadFile(s.Path()); err != nil || string(b) != "mine" {
		t.Errorf("the definition is %q, %v", b, err)
	}
	gitAdds(t, u, "src/main.go")
	if err := os.Remove(s.Path()); err != nil {
		t.Fatal(err)
	}
	wantText(t, u.ok("reset", "--yes"), "✓ The background service is off", "✓ Forgot 1 project")
	u.started(t, s, false)

	// The system does not say whether there is one.
	u.ok("relocate")
	for _, name := range []string{"launchctl", "systemctl"} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte("#!/bin/sh\necho 'no answer' >&2; exit 1\n"), 0o700); err != nil {
			t.Fatal(err)
		}
	}
	// Without a definition, there is no reason to speak of a service.
	if out := u.ok("doctor"); strings.Contains(out, "background service") {
		t.Errorf("doctor:\n%s", out)
	}
	if err := os.WriteFile(s.Path(), s.Render(service.Definition{Program: u.program}), 0o600); err != nil {
		t.Fatal(err)
	}
	out, err = u.run("doctor")
	mustNotWork(t, out, err)
	wantText(t, out, "✗ the background service", "no answer")
	out, err = u.run("reset", "--yes")
	mustNotWork(t, out, err, "no answer")
	gitAdds(t, u, "src/main.go")
	if err := os.Remove(s.Path()); err != nil {
		t.Fatal(err)
	}
	out = u.ok("reset", "--yes")
	wantText(t, out, "✓ Forgot 1 project")
	if strings.Contains(out, "service") {
		t.Errorf("reset:\n%s", out)
	}
}

func TestDoctorAndTheService(t *testing.T) {
	u, dir, s := withManager(t)
	if out := u.ok("doctor"); strings.Contains(out, "background service") {
		t.Errorf("it speaks of a service that is off:\n%s", out)
	}
	u.ok("service", "start")
	wantText(t, u.ok("doctor"), "✓ the background service runs")

	bad := func(part string) {
		t.Helper()
		out, err := u.run("doctor")
		if err == nil {
			t.Error("doctor found nothing")
		}
		wantText(t, out, "✗ the background service", part)
	}
	if err := os.WriteFile(filepath.Join(dir, "broken"), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	bad("does not run as it should")
	if err := os.Remove(filepath.Join(dir, "broken")); err != nil {
		t.Fatal(err)
	}
	b, err := os.ReadFile(s.Path())
	if err != nil {
		t.Fatal(err)
	}
	st, err := s.State()
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(s.Path(), []byte(strings.ReplaceAll(string(b), st.Program, "/gone/aimd")), 0o600); err != nil {
		t.Fatal(err)
	}
	bad("/gone/aimd, which is not there any more")
	if err := os.Remove(s.Path()); err != nil {
		t.Fatal(err)
	}
	bad("won't start at the next login")
}
