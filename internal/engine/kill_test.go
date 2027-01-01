package engine_test

import (
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/CyberSecAuto-Labs/aimd/internal/engine"
	"github.com/CyberSecAuto-Labs/aimd/internal/testkit"
)

// The crash tests stop an operation from inside, so deferred calls still run. Here a
// real process is killed, and leaves everything as it is: locks, open files, git
// commands and half-written files.

const killVar = "AIMD_TEST_KILL" // <command> <step> <folder> <key> <key of the plain folder>

var killable = map[string]func(w *testkit.World, e *engine.Engine) error{
	"save": save,
	"restore": func(w *testkit.World, e *engine.Engine) error {
		_, err := restoreIn(w, e, w.Git, "", "notes")
		return err
	},
}

func killAt(t *testing.T, w *testkit.World, command, step string) {
	t.Helper()
	c := exec.Command(os.Args[0], "-test.run=^TestKilledProcess$")
	c.Env = append(os.Environ(), killVar+"="+strings.Join([]string{command, step, filepath.Dir(w.Home), w.Git.Key, w.Plain.Key}, "\n"))
	out, err := c.CombinedOutput()
	var exit *exec.ExitError
	if !errors.As(err, &exit) {
		t.Fatalf("the process ended on its own: %v\n%s", err, out)
	}
	if st, ok := exit.Sys().(syscall.WaitStatus); !ok || !st.Signaled() || st.Signal() != syscall.SIGKILL {
		t.Fatalf("the process was not killed: %v\n%s", err, out)
	}
}

// killed runs in the other process.
func killed(t *testing.T, order string) {
	f := strings.Split(order, "\n")
	w := testkit.Reopen(t, f[2], f[3], f[4])
	e := w.Engine()
	e.Step = func(name string) error {
		if name == f[1] {
			_ = syscall.Kill(os.Getpid(), syscall.SIGKILL)
			time.Sleep(time.Minute) // until the signal arrives; without a timer, Go may call it a deadlock
		}
		return nil
	}
	if err := killable[f[0]](w, e); err != nil {
		t.Error(err)
	}
}

func TestKilledProcess(t *testing.T) {
	if order := os.Getenv(killVar); order != "" {
		killed(t, order)
		return
	}
	t.Parallel()
	edited := files{"AGENTS.md": "agents 1", "notes/a": "local edit"}
	// A restore's backup has the edit, but does not take the missing file for a deletion.
	backup := files{"AGENTS.md": "agents 1", "notes/a": "local edit", "notes/b": "b 1"}
	for command, steps := range map[string][]string{
		"save":    {"shared", "record", "commit", "committed", "push"},
		"restore": {"commit", "committed", "swap", "swapped", "push"},
	} {
		for _, step := range steps {
			t.Run(command+" at "+step, func(t *testing.T) {
				t.Parallel()
				w := tracked(t)
				w.Git.Write("notes/a", "local edit")
				w.Git.Remove("notes/b")
				if step == "shared" {
					w.Git.Write(".git/info/exclude", "") // so that there is something to write
				}
				killAt(t, w, command, step)

				after := edited
				if command == "restore" {
					after = backup
				}
				if step == "shared" || step == "record" || step == "commit" {
					w.WantSaved(w.Git, trackedFiles)
				} else {
					w.WantSaved(w.Git, after)
				}
				w.WantSaved(w.Plain, files{"todo/x": "x 1"})
				for _, content := range []string{"a 1", "local edit"} {
					if !slices.Contains(w.Contents(w.Git, "notes/a"), content) && !slices.Contains(contentsOf(t, w.Git), content) {
						t.Errorf("%q is lost", content)
					}
				}
				if got := testkit.WouldAdd(t, w.Git.Root); step != "shared" && !slices.Equal(got, []string{"src/main.go"}) {
					t.Errorf("git add -A stages %q", got)
				}

				w.Plain.Write("todo/x", "x 2")
				w.Save(w.Plain) // another project, which needs the same lock
				if err := killable[command](w, w.Engine()); err != nil {
					t.Fatalf("second try: %v", err)
				}
				w.WantSaved(w.Plain, files{"todo/x": "x 2"})
				w.WantSaved(w.Git, after)
				if got := w.Git.Read("notes/a") + ", " + w.Git.Read("notes/b"); command == "restore" && got != "a 1, b 1" {
					t.Errorf("restored %q", got)
				}
				if here, there := headOf(t, w), testkit.Git(t, w.Remote, "rev-parse", "main"); here != strings.TrimSpace(there) {
					t.Error("the remote is behind")
				}
				if got := testkit.WouldAdd(t, w.Git.Root); !slices.Equal(got, []string{"src/main.go"}) {
					t.Errorf("git add -A stages %q", got)
				}
			})
		}
	}
}
