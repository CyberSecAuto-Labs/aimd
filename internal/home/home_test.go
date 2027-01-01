package home_test

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/CyberSecAuto-Labs/aimd/internal/home"
)

func TestDirUsesAimdHome(t *testing.T) {
	want := t.TempDir()
	t.Setenv("AIMD_HOME", want)
	got, err := home.Dir()
	if err != nil {
		t.Fatalf("Dir: %v", err)
	}
	if got != want {
		t.Errorf("Dir() = %q, want %q", got, want)
	}
}

func TestDirDefaultsToUserHome(t *testing.T) {
	user := t.TempDir()
	t.Setenv("AIMD_HOME", "")
	t.Setenv("HOME", user)
	got, err := home.Dir()
	if err != nil {
		t.Fatalf("Dir: %v", err)
	}
	if want := filepath.Join(user, ".aimd"); got != want {
		t.Errorf("Dir() = %q, want %q", got, want)
	}
}

func TestDirRejectsRelativeAimdHome(t *testing.T) {
	t.Setenv("AIMD_HOME", "some/folder")
	if got, err := home.Dir(); err == nil {
		t.Fatalf("Dir() = %q, want an error for a relative AIMD_HOME", got)
	}
}

func TestRecordRoundTripIsPrivate(t *testing.T) {
	t.Parallel()
	dir := filepath.Join(t.TempDir(), "aimd")
	rec, err := home.LoadRecord(dir)
	if err != nil {
		t.Fatalf("LoadRecord on a missing file: %v", err)
	}
	rec.Projects["k"] = home.Place{Path: "/p", Dev: 1, Ino: 1<<63 + 5, Git: true}
	rec.Answers["k"] = map[string]home.Answer{".env": {Save: true, KeyBlock: "abc"}}
	if err := rec.Save(dir); err != nil {
		t.Fatalf("Save: %v", err)
	}

	got, err := home.LoadRecord(dir)
	if err != nil {
		t.Fatalf("LoadRecord: %v", err)
	}
	if got.Format != 1 || got.Projects["k"] != rec.Projects["k"] || got.Answers["k"][".env"] != rec.Answers["k"][".env"] {
		t.Errorf("record did not survive the round trip: %+v", got)
	}

	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 1 {
		t.Fatalf("want only the record in %s, got %v", dir, entries)
	}
	fi, err := entries[0].Info()
	if err != nil {
		t.Fatal(err)
	}
	if fi.Mode().Perm() != 0o600 {
		t.Errorf("record mode = %o, want 600", fi.Mode().Perm())
	}
	if fi, err := os.Stat(dir); err != nil || fi.Mode().Perm() != 0o700 {
		t.Errorf("folder mode = %v (%v), want 700", fi.Mode().Perm(), err)
	}
}

func TestRecordRefusesNewerFormat(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "record.json"), []byte(`{"format":2}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := home.LoadRecord(dir); err == nil || !strings.Contains(err.Error(), "newer") {
		t.Fatalf("LoadRecord error = %v, want one that mentions a newer version", err)
	}
}

func TestRecordRefusesDamagedFile(t *testing.T) {
	t.Parallel()
	for _, content := range []string{"", "{", "{}"} {
		dir := t.TempDir()
		if err := os.WriteFile(filepath.Join(dir, "record.json"), []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
		if _, err := home.LoadRecord(dir); err == nil {
			t.Errorf("LoadRecord accepted %q", content)
		}
	}
}

func TestRecordSaveReportsFailure(t *testing.T) {
	t.Parallel()
	dir := filepath.Join(t.TempDir(), "taken")
	if err := os.WriteFile(dir, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := (&home.Record{Format: 1}).Save(dir); err == nil {
		t.Fatal("Save into a path that is a file reported success")
	}
	// A failed replacement must not leave the temporary file behind.
	dir = t.TempDir()
	if err := os.Mkdir(filepath.Join(dir, "record.json"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := (&home.Record{Format: 1}).Save(dir); err == nil {
		t.Fatal("Save over a folder reported success")
	}
	if entries, _ := os.ReadDir(dir); len(entries) != 1 {
		t.Errorf("leftovers after a failed save: %v", entries)
	}
}

func TestMachinePrefersConfigOverHostname(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("AIMD_HOME", dir)
	host, err := os.Hostname()
	if err != nil {
		t.Fatal(err)
	}

	check := func(flag, want string) {
		t.Helper()
		got, err := home.Machine(flag)
		if err != nil {
			t.Fatalf("Machine(%q): %v", flag, err)
		}
		if got != want {
			t.Errorf("Machine(%q) = %q, want %q", flag, got, want)
		}
	}
	check("", host)

	if err := (&home.Config{Remote: "r", MachineName: "laptop"}).Save(dir); err != nil {
		t.Fatalf("Save: %v", err)
	}
	check("", "laptop")
	check("x", "x")
}

func TestMachineReportsDamagedConfig(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("AIMD_HOME", dir)
	if err := os.WriteFile(filepath.Join(dir, "config"), []byte("{"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := home.Machine(""); err == nil {
		t.Fatal("Machine ignored a damaged config")
	}
	if got, err := home.Machine("x"); err != nil || got != "x" {
		t.Errorf("Machine(x) = %q, %v; the flag must win even then", got, err)
	}
}

func TestLoadConfig(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	if _, err := home.LoadConfig(dir); !errors.Is(err, home.ErrNoConfig) {
		t.Fatalf("LoadConfig on an empty folder: %v, want ErrNoConfig", err)
	}
	want := home.Config{Remote: "git@example.com:me/store.git", MachineName: "laptop"}
	if err := want.Save(dir); err != nil {
		t.Fatal(err)
	}
	got, err := home.LoadConfig(dir)
	if err != nil {
		t.Fatal(err)
	}
	if *got != want {
		t.Errorf("LoadConfig = %+v, want %+v", *got, want)
	}
}
