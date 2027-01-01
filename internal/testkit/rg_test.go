package testkit_test

import (
	"os"
	"path/filepath"
	"slices"
	"testing"

	"github.com/CyberSecAuto-Labs/aimd/internal/testkit"
)

func writeAll(t *testing.T, dir string, files map[string]string) {
	t.Helper()
	for p, content := range files {
		if err := os.MkdirAll(filepath.Dir(filepath.Join(dir, p)), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, p), []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
	}
}

func TestSearch(t *testing.T) {
	dir := t.TempDir()
	writeAll(t, dir, map[string]string{"a": "x needle", "d/b": "needle", "c": "nothing", ".hidden": "needle"})
	if got := testkit.Search(t, dir, "needle"); !slices.Equal(got, []string{"a", "d/b"}) {
		t.Errorf("Search = %q", got)
	}
	if got := testkit.Search(t, dir, "absent"); len(got) != 0 {
		t.Errorf("Search = %q", got)
	}
}

func TestWouldAdd(t *testing.T) {
	dir := t.TempDir()
	testkit.Git(t, dir, "init", "-q")
	writeAll(t, dir, map[string]string{"staged": "1", "new": "1", "hidden": "1", ".git/info/exclude": "/hidden\n"})
	testkit.Git(t, dir, "add", "staged")
	for range 2 { // the first call must not have staged anything for real
		if got := testkit.WouldAdd(t, dir); !slices.Equal(got, []string{"new", "staged"}) {
			t.Errorf("WouldAdd = %q", got)
		}
		if got := testkit.Git(t, dir, "ls-files"); got != "staged\n" {
			t.Errorf("the real index now holds %q", got)
		}
	}
}
