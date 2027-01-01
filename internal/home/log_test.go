package home_test

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/CyberSecAuto-Labs/aimd/internal/home"
)

func read(t *testing.T, path string) string {
	t.Helper()
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

// Whoever started aimd holds the log open, and goes on writing to the same file.
func TestTrimLog(t *testing.T) {
	path := filepath.Join(t.TempDir(), "aimd.log")
	f, err := os.OpenFile(path, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o644)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = f.Close() }()
	write := func(s string) {
		if _, err := f.WriteString(s); err != nil {
			t.Fatal(err)
		}
		if err := home.TrimLog(f, path, 10); err != nil {
			t.Fatal(err)
		}
	}
	write("0123456789")
	if fi, err := os.Stat(path); err != nil || fi.Mode().Perm() != 0o600 {
		t.Errorf("others can read the log: %v, %v", fi.Mode(), err)
	}
	if got := read(t, path); got != "0123456789" {
		t.Errorf("at the limit it has %q", got)
	}
	write("first")
	write("second")
	if got := read(t, path); got != "second" {
		t.Errorf("the log has %q", got)
	}
	if got := read(t, path+".1"); got != "0123456789first" {
		t.Errorf("the older log has %q", got)
	}
	if fi, err := os.Stat(path + ".1"); err != nil || fi.Mode().Perm() != 0o600 {
		t.Errorf("the older log: %v, %v", fi.Mode(), err)
	}
	write(strings.Repeat("x", 11))
	if got := read(t, path+".1"); !strings.HasPrefix(got, "second") {
		t.Errorf("the older log was not replaced: %q", got)
	}
}

// Only the file that this process writes to is a log.
func TestTrimLogTouchesNothingElse(t *testing.T) {
	dir := t.TempDir()
	notes, link, older := filepath.Join(dir, "notes"), filepath.Join(dir, "link"), filepath.Join(dir, "notes.1")
	for _, p := range []string{notes, older} {
		if err := os.WriteFile(p, []byte("long enough to be trimmed"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.Symlink(notes, link); err != nil {
		t.Fatal(err)
	}
	log, err := os.Create(filepath.Join(dir, "log"))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = log.Close() }()
	mine, err := os.OpenFile(notes, os.O_APPEND|os.O_WRONLY, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = mine.Close() }()
	for what, try := range map[string]func() error{
		"another file": func() error { return home.TrimLog(log, notes, 1) },
		"a link":       func() error { return home.TrimLog(mine, link, 1) },
		"nothing":      func() error { return home.TrimLog(log, filepath.Join(dir, "x"), 1) },
		"a folder":     func() error { return home.TrimLog(log, dir, 1) },
	} {
		if err := try(); err == nil {
			t.Errorf("%s was accepted", what)
		}
	}
	for _, p := range []string{notes, older} {
		if got := read(t, p); got != "long enough to be trimmed" {
			t.Errorf("%s has %q", p, got)
		}
	}
}
