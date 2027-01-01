//go:build planted

package scripts_test

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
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
	if err != nil {
		t.Fatal(err)
	}
	// A patch that is lost would otherwise not be missed.
	if len(patches) != plantedBugs {
		t.Fatalf("there are %d patches, want %d", len(patches), plantedBugs)
	}
	root, err := filepath.Abs("..")
	if err != nil {
		t.Fatal(err)
	}
	type bug struct {
		name, pkg, test string
		patch           []byte
	}
	var bugs []bug
	caughtBy := regexp.MustCompile(`(?m)^Caught by: (\S+) (Test\w+)$`)
	for i, p := range patches {
		patch, err := os.ReadFile(p)
		if err != nil {
			t.Fatal(err)
		}
		name, m := strings.TrimSuffix(filepath.Base(p), ".patch"), caughtBy.FindSubmatch(patch)
		if !strings.HasPrefix(name, fmt.Sprintf("%02d-", i+1)) || m == nil {
			t.Fatalf(`%s: want the number %02d and a line "Caught by: <package> <test>"`, name, i+1)
		}
		bugs = append(bugs, bug{name, string(m[1]), string(m[2]), patch})
	}

	// Compiling and testing takes much of a computer.
	atOnce := make(chan struct{}, 3)
	t.Run("caught", func(t *testing.T) {
		clean := copyOf(t, root)
		for _, b := range bugs {
			t.Run(b.name, func(t *testing.T) {
				t.Parallel()
				atOnce <- struct{}{}
				defer func() { <-atOnce }()
				// A test that fails anyway catches nothing.
				if result, out := runTest(t, clean, b.pkg, b.test); result != "pass" {
					t.Fatalf("without the bug, %s does not pass but: %q\n%s", b.test, result, out)
				}
				dir := copyOf(t, root)
				apply := exec.Command("git", "apply", "-")
				apply.Dir, apply.Stdin = dir, bytes.NewReader(b.patch)
				if out, err := apply.CombinedOutput(); err != nil {
					t.Fatalf("the patch does not apply: %v\n%s", err, out)
				}
				if result, out := runTest(t, dir, b.pkg, b.test); result != "fail" {
					t.Errorf("%s did not catch it but: %q\n%s", b.test, result, out)
				}
			})
		}
	})
}

// plantedBugs is how many patches there are.
const plantedBugs = 11

// runTest runs one test and returns "pass", "fail" or "skip", or "" if it did not run,
// for example because the code does not compile.
func runTest(t *testing.T, dir, pkg, test string) (result, out string) {
	t.Helper()
	run := exec.Command("go", "test", "-json", "-count=1", "-timeout=5m", "-run=^"+test+"$", "./"+pkg)
	run.Dir = dir
	b, err := run.CombinedOutput()
	var exit *exec.ExitError
	if err != nil && !errors.As(err, &exit) {
		t.Fatal(err)
	}
	var text strings.Builder
	for _, l := range strings.Split(string(b), "\n") {
		var event struct{ Action, Test, Output string }
		if json.Unmarshal([]byte(l), &event) != nil {
			text.WriteString(l + "\n")
			continue
		}
		text.WriteString(event.Output)
		if event.Test == test && slices.Contains([]string{"pass", "fail", "skip"}, event.Action) {
			result = event.Action
		}
	}
	return result, text.String()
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
