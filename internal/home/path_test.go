package home_test

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/CyberSecAuto-Labs/aimd/internal/home"
)

func TestAbs(t *testing.T) {
	dir, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(dir, "a/b"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("a/b", filepath.Join(dir, "link")); err != nil {
		t.Fatal(err)
	}
	t.Chdir(filepath.Join(dir, "a"))
	for given, want := range map[string]string{
		".":                  "a",
		"b":                  "a/b",
		"../link":            "link",
		"../link/x":          "link/x",
		"../link/../x":       "a/x",
		"b/./..//../link/..": "a",
		"missing/../x":       "a/x",
		dir + "/link/..":     "a",
	} {
		if got, err := home.Abs(given); err != nil || got != filepath.Join(dir, want) {
			t.Errorf("Abs(%q) = %q, %v, want %q", given, got, err, filepath.Join(dir, want))
		}
	}
	if got, err := home.Abs("/../.."); err != nil || got != "/" {
		t.Errorf("Abs = %q, %v", got, err)
	}
	if _, err := home.Abs(""); err == nil {
		t.Error("an empty path worked")
	}
}
