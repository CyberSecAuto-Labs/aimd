package scripts_test

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// fakeGH answers the API calls retry-ci.sh makes from files in $FAKE. Each rerun
// moves on to the next attempt, after one reply that still shows the old one.
const fakeGH = `#!/bin/sh
n=$(cat "$FAKE/attempt")
while [ $# -gt 0 ]; do
	case "$1" in
		--jq) filter=$2; shift ;;
		repos/*) path=$1 ;;
	esac
	shift
done
case "$path" in
	*/rerun-failed-jobs) touch "$FAKE/stale"; echo "$n" >>"$FAKE/reruns"; exit 0 ;;
	*/jobs*) file=$FAKE/jobs.$n ;;
	*/commits/*) file=$FAKE/head ;;
	*)
		file=$FAKE/run.$n
		if [ -e "$FAKE/stale" ]; then
			rm "$FAKE/stale"
			echo $((n + 1)) >"$FAKE/attempt"
		fi
		;;
esac
exec jq -r "$filter" "$file"
`

func TestRetryCI(t *testing.T) {
	if _, err := exec.LookPath("jq"); err != nil {
		t.Skip("jq is not installed")
	}
	script, err := filepath.Abs("retry-ci.sh")
	if err != nil {
		t.Fatal(err)
	}
	const (
		passed   = `{"name":"lint","conclusion":"success","steps":[{}],"runner_name":"r"}`
		noRunner = `{"name":"mac","conclusion":"cancelled","steps":[],"runner_name":""}`
		skipped  = `{"name":"coverage","conclusion":"skipped","steps":[],"runner_name":null}`
		failed   = `{"name":"test","conclusion":"failure","steps":[{}],"runner_name":"r"}`
		stopped  = `{"name":"test","conclusion":"cancelled","steps":[{}],"runner_name":"r"}`
	)
	type attempt struct{ conclusion, jobs string }
	lost := attempt{"failure", passed + "," + noRunner + "," + skipped}
	good := attempt{"success", passed}
	cases := []struct {
		name     string
		attempts []attempt
		head     string
		reruns   int
		passed   bool
		fails    bool
	}{
		{"passes on the second try", []attempt{lost, good}, "abc", 1, true, false},
		{"passes on the third try", []attempt{lost, lost, good}, "abc", 2, true, false},
		{"gives up after three", []attempt{lost, lost, lost}, "abc", 2, false, true},
		{"real failure", []attempt{{"failure", passed + "," + failed}}, "abc", 0, false, false},
		{"real failure beside a missing runner", []attempt{{"failure", failed + "," + noRunner}}, "abc", 0, false, false},
		{"real failure on the rerun", []attempt{lost, {"failure", failed}}, "abc", 1, false, false},
		{"job stopped while running", []attempt{{"failure", stopped + "," + skipped}}, "abc", 0, false, false},
		{"run cancelled by a newer push", []attempt{{"cancelled", noRunner}}, "abc", 0, false, false},
		{"branch has moved on", []attempt{lost}, "def", 0, false, false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			write := func(name, content string, mode os.FileMode) {
				t.Helper()
				if err := os.WriteFile(filepath.Join(dir, name), []byte(content), mode); err != nil {
					t.Fatal(err)
				}
			}
			write("gh", fakeGH, 0o755)
			write("attempt", "1", 0o644)
			write("head", `{"sha":"`+tc.head+`"}`, 0o644)
			write("output", "", 0o644)
			for i, a := range tc.attempts {
				n := string(rune('1' + i))
				write("run."+n, `{"status":"completed","conclusion":"`+a.conclusion+`","run_attempt":`+n+`,"head_branch":"main","head_sha":"abc"}`, 0o644)
				write("jobs."+n, `{"jobs":[`+a.jobs+`]}`, 0o644)
			}
			cmd := exec.Command("sh", script, "42")
			cmd.Env = append(os.Environ(),
				"PATH="+dir+string(os.PathListSeparator)+os.Getenv("PATH"),
				"FAKE="+dir, "GITHUB_REPOSITORY=o/r", "GITHUB_OUTPUT="+filepath.Join(dir, "output"),
				"RETRY_POLL_SECONDS=0")
			out, err := cmd.CombinedOutput()
			if (err != nil) != tc.fails {
				t.Fatalf("err = %v, want failure %v\n%s", err, tc.fails, out)
			}
			reruns, _ := os.ReadFile(filepath.Join(dir, "reruns"))
			if got := strings.Count(string(reruns), "\n"); got != tc.reruns {
				t.Errorf("reruns = %d, want %d\n%s", got, tc.reruns, out)
			}
			output, err := os.ReadFile(filepath.Join(dir, "output"))
			if err != nil {
				t.Fatal(err)
			}
			if got := strings.Contains(string(output), "passed=true"); got != tc.passed {
				t.Errorf("passed = %v, want %v\n%s", got, tc.passed, out)
			}
		})
	}
}
