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
	if err := home.TrimLog(path, 10); err != nil {
		t.Errorf("without a log: %v", err)
	}
	f, err := os.OpenFile(path, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o644)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = f.Close() }()
	write := func(s string) {
		if _, err := f.WriteString(s); err != nil {
			t.Fatal(err)
		}
		if err := home.TrimLog(path, 10); err != nil {
			t.Fatal(err)
		}
	}
	write("0123456789")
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

func TestTrimLogOnlyTouchesFiles(t *testing.T) {
	dir := t.TempDir()
	target, link := filepath.Join(dir, "notes"), filepath.Join(dir, "log")
	if err := os.WriteFile(target, []byte("long enough to be trimmed"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(target, link); err != nil {
		t.Fatal(err)
	}
	if err := home.TrimLog(link, 1); err == nil {
		t.Error("a link was accepted")
	}
	if got := read(t, target); got != "long enough to be trimmed" {
		t.Errorf("the file behind the link has %q", got)
	}
}
