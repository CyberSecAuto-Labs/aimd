package service

import (
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

const wantPlist = `<?xml version="1.0" encoding="UTF-8"?>
<!DOCTYPE plist PUBLIC "-//Apple//DTD PLIST 1.0//EN" "http://www.apple.com/DTDs/PropertyList-1.0.dtd">
<!-- Written by aimd service start. aimd service stop removes it. -->
<plist version="1.0">
<dict>
	<key>Label</key>
	<string>com.aimd</string>
	<key>ProgramArguments</key>
	<array>
		<string>/opt/homebrew/bin/aimd</string>
		<string>watch</string>
		<string>--service</string>
	</array>
	<key>EnvironmentVariables</key>
	<dict>
		<key>AIMD_HOME</key>
		<string>/x/aimd</string>
		<key>PATH</key>
		<string>/opt/homebrew/bin:/usr/bin</string>
	</dict>
	<key>RunAtLoad</key>
	<true/>
	<key>KeepAlive</key>
	<true/>
	<key>ExitTimeOut</key>
	<integer>30</integer>
	<key>Umask</key>
	<integer>63</integer>
	<key>StandardOutPath</key>
	<string>/x/aimd.log</string>
	<key>StandardErrorPath</key>
	<string>/x/aimd.log</string>
</dict>
</plist>
`

const wantUnit = `# Written by aimd service start. aimd service stop removes it.
[Unit]
Description=aimd: save private AI context files
StartLimitIntervalSec=0

[Service]
ExecStart="/opt/homebrew/bin/aimd" "watch" "--service"
Environment="AIMD_HOME=/x/aimd"
Environment="PATH=/opt/homebrew/bin:/usr/bin"
Restart=always
RestartSec=5
TimeoutStopSec=30
UMask=0077

[Install]
WantedBy=default.target
`

var example = Definition{
	Program: "/opt/homebrew/bin/aimd", Args: []string{"watch", "--service"}, Log: "/x/aimd.log",
	Env: map[string]string{"PATH": "/opt/homebrew/bin:/usr/bin", "AIMD_HOME": "/x/aimd"},
}

func TestRender(t *testing.T) {
	if got := string(launchd{}.render("com.aimd", example)); got != wantPlist {
		t.Errorf("launchd:\n%s", got)
	}
	if got := string(systemd{}.render("aimd", example)); got != wantUnit {
		t.Errorf("systemd:\n%s", got)
	}
}

// difficult has characters that mean something to launchd, systemd or a shell.
var difficult = Definition{
	Program: `/Users/a b/"q" & <x>/100%h $HOME \n é/aimd`, Args: []string{"watch", "--store", `/s t/'%i' ${PATH}`},
	Log: "/Users/a b/<&>.log", Env: map[string]string{"PATH": `/a b:/c&d:/%h:/"$x"\`},
}

func TestProgramIsReadBack(t *testing.T) {
	for _, d := range []Definition{example, difficult} {
		for _, sys := range []system{launchd{}, systemd{}} {
			if got := sys.program(sys.render("x", d)); got != d.Program {
				t.Errorf("%T: program %q, want %q", sys, got, d.Program)
			}
		}
	}
	for _, sys := range []system{launchd{}, systemd{}} {
		if got := sys.program([]byte("something else")); got != "" {
			t.Errorf("%T found %q", sys, got)
		}
	}
}

// What macOS reads in the definition is what was meant.
func TestDifficultPathsOnMacOS(t *testing.T) {
	if _, err := exec.LookPath("plutil"); err != nil {
		t.Skip("only on macOS")
	}
	path := filepath.Join(t.TempDir(), "x.plist")
	if err := os.WriteFile(path, launchd{}.render("x", difficult), 0o600); err != nil {
		t.Fatal(err)
	}
	for key, want := range map[string]string{
		"ProgramArguments.0": difficult.Program, "ProgramArguments.3": difficult.Args[2],
		"EnvironmentVariables.PATH": difficult.Env["PATH"], "StandardOutPath": difficult.Log,
	} {
		out, err := exec.Command("plutil", "-extract", key, "raw", "-n", "-o", "-", path).Output()
		if err != nil || string(out) != want {
			t.Errorf("%s = %q, %v, want %q", key, out, err, want)
		}
	}
}

func TestWhatCannotBeWrittenIsRefused(t *testing.T) {
	user := t.TempDir()
	t.Setenv("HOME", user)
	s, err := For(filepath.Join(user, ".aimd"))
	if errors.Is(err, ErrUnsupported) {
		t.Skip(err)
	}
	if err != nil {
		t.Fatal(err)
	}
	for _, value := range []string{"/a\nExecStart=/bin/x", "/a\x01", "/a\xff"} {
		d := example
		d.Env = map[string]string{"PATH": value}
		if err := s.Start(d); err == nil {
			t.Errorf("%q was accepted", value)
		}
	}
	if _, err := os.Stat(s.Path()); err == nil {
		t.Error("a definition was written")
	}
}

// systemd accepts almost anything in a setting, but not in the path of the program.
func TestProgramThatSystemdCannotRun(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	t.Setenv("XDG_CONFIG_HOME", "")
	standIn(t, "systemctl", "echo 0")
	s, err := on("linux", "/x")
	if err != nil {
		t.Fatal(err)
	}
	for _, program := range []string{`/a"b/aimd`, `/a'b/aimd`, `/a\b/aimd`} {
		d := example
		d.Program = program
		if err := s.Start(d); err == nil || !strings.Contains(err.Error(), "move aimd") {
			t.Errorf("%s: %v", program, err)
		}
	}
	if _, err := os.Stat(s.Path()); err == nil {
		t.Error("a definition was written")
	}
}

// Without an answer from the system, nothing is known, least of all that it is off.
func TestLaunchdGivesNoAnswer(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	deaf := filepath.Join(t.TempDir(), "deaf")
	standIn(t, "launchctl", `[ ! -f '`+deaf+`' ] || { echo "not permitted" >&2; exit 1; }; `+fakeLaunchctl)
	s, err := on("darwin", "/x")
	if err != nil {
		t.Fatal(err)
	}
	if err := s.Start(example); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(deaf, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if st, err := s.State(); err == nil || !st.Installed || st.Program != example.Program {
		t.Errorf("state = %+v, %v; what the definition says is known", st, err)
	}
	if err := s.Stop(); err == nil {
		t.Error("it says that the service is off")
	}
	if _, err := os.Stat(s.Path()); err != nil {
		t.Errorf("the definition of a service that runs is gone: %v", err)
	}
}

// A link to something that is not there now is still somebody's.
func TestDanglingLinkIsNotOurs(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	s, err := on("darwin", "/x")
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Dir(s.Path()), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("/not/there", s.Path()); err != nil {
		t.Fatal(err)
	}
	if exists, ours, err := s.Ours(); !exists || ours || err != nil {
		t.Errorf("exists %v, ours %v, %v", exists, ours, err)
	}
}

func TestNames(t *testing.T) {
	user := t.TempDir()
	t.Setenv("HOME", user)
	t.Setenv("XDG_CONFIG_HOME", "")
	standIn(t, "systemctl", "")
	at := func(goos, home string) *Service {
		s, err := on(goos, home)
		if err != nil {
			t.Fatal(err)
		}
		return s
	}
	if got, want := at("darwin", filepath.Join(user, ".aimd")).Path(), filepath.Join(user, "Library/LaunchAgents/com.aimd.plist"); got != want {
		t.Errorf("path = %s, want %s", got, want)
	}
	if got, want := at("darwin", filepath.Join(user, ".aimd")).LogPath(), filepath.Join(user, "Library/Logs/aimd.log"); got != want {
		t.Errorf("log = %s, want %s", got, want)
	}
	if got, want := at("linux", filepath.Join(user, ".aimd")).Path(), filepath.Join(user, ".config/systemd/user/aimd.service"); got != want {
		t.Errorf("path = %s, want %s", got, want)
	}
	a, b := at("darwin", "/other/a"), at("darwin", "/other/b")
	if a.Name() == b.Name() || a.LogPath() == b.LogPath() || !strings.HasPrefix(a.Name(), "com.aimd-") || len(a.Name()) != len("com.aimd-")+8 {
		t.Errorf("names = %s and %s", a.Name(), b.Name())
	}
	if _, err := on("plan9", "/x"); !errors.Is(err, ErrUnsupported) {
		t.Errorf("elsewhere: %v", err)
	}
}

func TestOurs(t *testing.T) {
	user := t.TempDir()
	t.Setenv("HOME", user)
	s, err := on("darwin", filepath.Join(user, ".aimd"))
	if err != nil {
		t.Fatal(err)
	}
	look := func() [2]bool {
		exists, ours, err := s.Ours()
		if err != nil {
			t.Fatal(err)
		}
		return [2]bool{exists, ours}
	}
	if got := look(); got != [2]bool{false, false} {
		t.Errorf("nothing there: %v", got)
	}
	if err := os.MkdirAll(filepath.Dir(s.Path()), 0o700); err != nil {
		t.Fatal(err)
	}
	for text, want := range map[string][2]bool{"<plist/>": {true, false}, string(s.render(example)): {true, true}} {
		if err := os.WriteFile(s.Path(), []byte(text), 0o600); err != nil {
			t.Fatal(err)
		}
		if got := look(); got != want {
			t.Errorf("%.20q: %v, want %v", text, got, want)
		}
	}
}

// standIn puts a program on PATH that runs a shell script, and returns what it was
// called with.
func standIn(t *testing.T, name, script string) func() []string {
	t.Helper()
	dir := t.TempDir()
	text := "#!/bin/sh\ncd '" + dir + "'\necho \"$*\" >>calls\n" + script
	if err := os.WriteFile(filepath.Join(dir, name), []byte(text), 0o700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", dir+":/usr/bin:/bin")
	return func() []string {
		b, _ := os.ReadFile(filepath.Join(dir, "calls"))
		return strings.Split(strings.TrimSpace(string(b)), "\n")
	}
}

const fakeLaunchctl = `case $1 in
bootstrap) [ -f on ] && { echo "Bootstrap failed: 5: Input/output error" >&2; exit 5; }; cp "$3" on;;
bootout) [ -f on ] || { echo "Boot-out failed: 3: No such process" >&2; exit 3; }; mv on leaving;;
print) if [ -f leaving ]; then rm leaving; elif [ ! -f on ]; then exit 113; fi; printf 'x = {\n\tstate = running\n\tpid = 4242\n\tsub = {\n\t\tpid = 7\n\t}\n}\n';;
esac`

func TestLaunchd(t *testing.T) {
	user := t.TempDir()
	t.Setenv("HOME", user)
	calls := standIn(t, "launchctl", fakeLaunchctl)
	s, err := on("darwin", filepath.Join(user, ".aimd"))
	if err != nil {
		t.Fatal(err)
	}
	state := func(want State) {
		t.Helper()
		got, err := s.State()
		if err != nil || !reflect.DeepEqual(got, want) {
			t.Errorf("state = %+v, %v, want %+v", got, err, want)
		}
	}
	state(State{})
	if err := s.Stop(); err != nil {
		t.Errorf("stop without start: %v", err)
	}
	for range 2 { // the second time, it has to go away first
		if err := s.Start(example); err != nil {
			t.Fatalf("start: %v\n%q", err, calls())
		}
		state(State{Installed: true, AtLogin: true, Running: true, PID: 4242, Program: example.Program})
	}
	for range 2 {
		if err := s.Stop(); err != nil {
			t.Errorf("stop: %v", err)
		}
		state(State{})
	}
	if _, err := os.Stat(s.Path()); !os.IsNotExist(err) {
		t.Errorf("the definition is still there: %v", err)
	}
}

func TestLaunchdSwitchedOff(t *testing.T) {
	user := t.TempDir()
	t.Setenv("HOME", user)
	calls := standIn(t, "launchctl", `case $1 in
enable) touch enabled;; print) [ -f on ] || exit 113;; bootstrap) [ -f enabled ] || { echo "Bootstrap failed: 119: Service is disabled" >&2; exit 119; }; touch on;; bootout) exit 3;; esac`)
	s, err := on("darwin", filepath.Join(user, ".aimd"))
	if err != nil {
		t.Fatal(err)
	}
	if err := s.Start(example); err != nil {
		t.Errorf("start: %v\n%q", err, calls())
	}
}

func TestFailedStartLeavesNothing(t *testing.T) {
	for goos, program := range map[string]string{"darwin": "launchctl", "linux": "systemctl"} {
		user := t.TempDir()
		t.Setenv("HOME", user)
		t.Setenv("XDG_CONFIG_HOME", "")
		standIn(t, program, `echo "no bus here" >&2; exit 1`)
		s, err := on(goos, filepath.Join(user, ".aimd"))
		if err != nil {
			t.Fatal(err)
		}
		if err := s.Start(example); err == nil || !strings.Contains(err.Error(), "no bus here") {
			t.Errorf("%s: start = %v", goos, err)
		}
		if _, err := os.Stat(s.Path()); !os.IsNotExist(err) {
			t.Errorf("%s: the definition would start at the next login", goos)
		}
	}
}

func TestSystemd(t *testing.T) {
	user := t.TempDir()
	t.Setenv("HOME", user)
	t.Setenv("XDG_CONFIG_HOME", filepath.Join(user, "conf"))
	calls := standIn(t, "systemctl", `case "$2 $3" in
"restart aimd.service") touch on;; "disable --now") rm -f on;; "show "*) [ -f on ] && echo 4242 || echo 0;; "is-enabled "*) [ ! -f disabled ];; esac`)
	s, err := on("linux", filepath.Join(user, ".aimd"))
	if err != nil {
		t.Fatal(err)
	}
	if want := filepath.Join(user, "conf/systemd/user/aimd.service"); s.Path() != want {
		t.Errorf("path = %s", s.Path())
	}
	if err := s.Start(example); err != nil {
		t.Fatal(err)
	}
	if st, err := s.State(); err != nil || !st.Running || !st.AtLogin || st.PID != 4242 || st.Program != example.Program {
		t.Errorf("state = %+v, %v", st, err)
	}
	// Disabled by hand, it goes on until the next login.
	disabled, _, _ := strings.Cut(os.Getenv("PATH"), ":")
	if err := os.WriteFile(filepath.Join(disabled, "disabled"), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if st, err := s.State(); err != nil || !st.Installed || !st.Running || st.AtLogin {
		t.Errorf("state = %+v, %v", st, err)
	}
	if err := s.Stop(); err != nil {
		t.Fatal(err)
	}
	if st, err := s.State(); err != nil || st != (State{}) {
		t.Errorf("state = %+v, %v", st, err)
	}
	got := strings.Join(calls(), "\n")
	for _, want := range []string{"--user daemon-reload\n--user enable aimd.service\n--user restart aimd.service", "--user disable --now aimd.service\n--user daemon-reload"} {
		if !strings.Contains(got, want) {
			t.Errorf("%q is missing in:\n%s", want, got)
		}
	}
}

func TestLinuxWithoutSystemd(t *testing.T) {
	t.Setenv("PATH", t.TempDir())
	if _, err := on("linux", "/x/aimd"); !errors.Is(err, ErrUnsupported) {
		t.Errorf("err = %v", err)
	}
}
