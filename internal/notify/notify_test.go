package notify

import (
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

// standIn puts programs on PATH that write down their arguments, and returns a
// function that reads them.
func standIn(t *testing.T, names ...string) func() []string {
	t.Helper()
	dir := t.TempDir()
	log := filepath.Join(dir, "args")
	for _, name := range names {
		script := "#!/bin/sh\nfor a; do printf '%s\\0' \"$a\"; done >'" + log + "'\n"
		if err := os.WriteFile(filepath.Join(dir, name), []byte(script), 0o700); err != nil {
			t.Fatal(err)
		}
	}
	t.Setenv("PATH", dir+":/usr/bin:/bin")
	return func() []string {
		b, err := os.ReadFile(log)
		if err != nil {
			t.Fatal(err)
		}
		return strings.Split(strings.TrimSuffix(string(b), "\x00"), "\x00")
	}
}

func TestTextIsNotCode(t *testing.T) {
	for _, text := range []string{
		`my "app": done`, `a\b`, `" & (do shell script "touch /tmp/x") & "`, "-e", "$(touch x)", "`x`",
	} {
		args := standIn(t, "osascript", "notify-send")
		if err := send("darwin", "aimd", text); err != nil {
			t.Fatal(err)
		}
		got := args()
		if !slices.Equal(got[len(got)-2:], []string{"aimd", text}) {
			t.Errorf("osascript got %q", got)
		}
		if err := send("linux", "aimd", text); err != nil {
			t.Fatal(err)
		}
		if got := args(); !slices.Equal(got, []string{"--app-name=aimd", "--", "aimd", strings.ReplaceAll(text, "&", "&amp;")}) {
			t.Errorf("notify-send got %q", got)
		}
		if slices.ContainsFunc(got[:len(got)-2], func(a string) bool { return strings.Contains(a, text) && text != "-e" }) {
			t.Errorf("the text is part of the script: %q", got)
		}
	}
	args := standIn(t, "notify-send")
	if err := send("linux", "aimd", "<b>a & b</b>"); err != nil {
		t.Fatal(err)
	}
	if got := args(); !slices.Equal(got, []string{"--app-name=aimd", "--", "aimd", "&lt;b&gt;a &amp; b&lt;/b&gt;"}) {
		t.Errorf("notify-send got %q", got)
	}
}

func TestLineBreaksAreRemoved(t *testing.T) {
	args := standIn(t, "osascript")
	if err := send("darwin", "aimd", "a\nb\x1b[31m"); err != nil {
		t.Fatal(err)
	}
	if got := args(); strings.ContainsAny(got[len(got)-1], "\n\x1b") {
		t.Errorf("got %q", got)
	}
}

func TestWithoutAProgram(t *testing.T) {
	t.Setenv("PATH", t.TempDir())
	if err := send("linux", "aimd", "x"); err == nil {
		t.Error("no error, although nobody can have seen it")
	}
}

// The script itself is real AppleScript. Only compiled, so that nothing pops up.
func TestScriptCompiles(t *testing.T) {
	osacompile, err := exec.LookPath("osacompile")
	if err != nil {
		t.Skip("only on macOS")
	}
	args := []string{"-o", filepath.Join(t.TempDir(), "x.scpt")}
	for _, line := range script {
		args = append(args, "-e", line)
	}
	if out, err := exec.Command(osacompile, args...).CombinedOutput(); err != nil {
		t.Errorf("%v: %s", err, out)
	}
}
