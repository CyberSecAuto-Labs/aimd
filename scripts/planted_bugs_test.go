//go:build planted

package scripts_test

import (
	"bytes"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
)

// Each patch in planted-bugs puts a dangerous bug back in and names the test that
// must fail then. This shows that the tests can catch what they are there for:
//
//	go test -tags planted ./scripts/
//
// If a patch does not apply any more, make the same mistake in the present code and
// save it with git diff, under the same two lines.
func TestPlantedBugs(t *testing.T) {
	patches, err := filepath.Glob("planted-bugs/*.patch")
	if err != nil || len(patches) == 0 {
		t.Fatalf("no patches: %v", err)
	}
	root, err := filepath.Abs("..")
	if err != nil {
		t.Fatal(err)
	}
	// Compiling and testing takes much of a computer.
	atOnce := make(chan struct{}, 3)
	for _, p := range patches {
		patch, err := os.ReadFile(p)
		if err != nil {
			t.Fatal(err)
		}
		t.Run(strings.TrimSuffix(filepath.Base(p), ".patch"), func(t *testing.T) {
			t.Parallel()
			atOnce <- struct{}{}
			defer func() { <-atOnce }()
			m := regexp.MustCompile(`(?m)^Caught by: (\S+) (Test\w+)$`).FindSubmatch(patch)
			if m == nil {
				t.Fatal(`the patch has no line "Caught by: <package> <test>"`)
			}
			pkg, test := string(m[1]), string(m[2])
			dir := copyOf(t, root)
			apply := exec.Command("git", "apply", "-")
			apply.Dir, apply.Stdin = dir, bytes.NewReader(patch)
			if out, err := apply.CombinedOutput(); err != nil {
				t.Fatalf("the patch does not apply: %v\n%s", err, out)
			}
			run := exec.Command("go", "test", "-count=1", "-timeout=5m", "-run=^"+test+"$", "./"+pkg)
			run.Dir = dir
			out, err := run.CombinedOutput()
			var exit *exec.ExitError
			if err != nil && !errors.As(err, &exit) {
				t.Fatal(err)
			}
			// A failure to build is not a caught bug.
			if !strings.Contains(string(out), "--- FAIL: "+test+" ") {
				t.Errorf("%s did not catch it:\n%s", test, out)
			}
		})
	}
}

// copyOf copies the repository's files, also those not committed yet.
func copyOf(t *testing.T, root string) string {
	t.Helper()
	out, err := exec.Command("git", "-C", root, "ls-files", "-z", "--cached", "--others", "--exclude-standard").Output()
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	for _, name := range strings.Split(strings.TrimSuffix(string(out), "\x00"), "\x00") {
		b, err := os.ReadFile(filepath.Join(root, name))
		if errors.Is(err, os.ErrNotExist) {
			continue // deleted, but not committed yet
		}
		if err != nil {
			t.Fatal(err)
		}
		to := filepath.Join(dir, name)
		if err := os.MkdirAll(filepath.Dir(to), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(to, b, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	return dir
}
