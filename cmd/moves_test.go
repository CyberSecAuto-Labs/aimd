package cmd_test

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/CyberSecAuto-Labs/aimd/internal/testkit"
)

func (u *user) rename(from, to string) {
	u.t.Helper()
	if err := os.Rename(filepath.Join(u.Git.Root, from), filepath.Join(u.Git.Root, to)); err != nil {
		u.t.Fatal(err)
	}
}

func TestSaveFollowsARename(t *testing.T) {
	u := tracking(t)
	u.rename("notes", "ideas")
	const warning = "notes/ is now ideas/, where Git can see it. Run `aimd save` in a terminal to hide and save it there"
	for _, command := range []string{"save", "status"} {
		if out := u.ok(command); !strings.Contains(out, warning) || strings.Contains(out, "deleted") {
			t.Errorf("aimd %s:\n%s", command, out)
		}
	}
	out, err := u.answer("y\n", "save")
	if err != nil || !strings.Contains(out, "notes/ is now ideas/, where Git can see it. Hide and save it there? [y/N]") ||
		!strings.Contains(out, "Tracking ideas/ instead of notes/") {
		t.Errorf("save: %v\n%s", err, out)
	}
	u.WantSaved(u.Git, map[string]string{"AGENTS.md": "agents 1", "ideas/a": "a 1", "ideas/b": "b 1"})
	if out := u.ok("log", "notes/a"); !strings.Contains(out, "added") {
		t.Errorf("the versions under the old name:\n%s", out)
	}
	if out := u.ok("status"); strings.Contains(out, "notes") || !strings.Contains(out, "saved and pushed") {
		t.Errorf("status:\n%s", out)
	}
}

func TestNotifiesAboutARename(t *testing.T) {
	u := tracking(t)
	s := startService(u, "--service")
	s.rounds(1)
	u.rename("notes", "ideas")
	s.want("aimd: app: something private was renamed, and Git can see it. Run `aimd save` there")
	if out := u.ok("save", "--yes"); !strings.Contains(out, "Tracking ideas/") {
		t.Errorf("save:\n%s", out)
	}
}

func TestWarnsAboutANewRepositoryInside(t *testing.T) {
	u := tracking(t)
	testkit.Git(t, filepath.Join(u.Git.Root, "notes"), "init", "-q")
	const warning = "notes/ has become a Git repository of its own, and that one can see private files in it"
	for _, command := range []string{"save", "status"} {
		if out := u.ok(command); !strings.Contains(out, warning) {
			t.Errorf("aimd %s:\n%s", command, out)
		}
	}
	u.Git.Write("notes/.git/info/exclude", "*\n")
	if out := u.ok("status"); strings.Contains(out, warning) {
		t.Errorf("it is hidden there, but:\n%s", out)
	}
}
