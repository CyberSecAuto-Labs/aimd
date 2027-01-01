package engine_test

import (
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/CyberSecAuto-Labs/aimd/internal/engine"
	"github.com/CyberSecAuto-Labs/aimd/internal/history"
	"github.com/CyberSecAuto-Labs/aimd/internal/testkit"
)

func TestDryRunWritesNothing(t *testing.T) {
	t.Parallel()
	w := tracked(t)
	w.Git.Write("notes/a", "a 2")
	w.Git.Write("notes/new", "n")
	w.Git.Write("more/x", "x")
	w.Git.Remove("AGENTS.md")
	w.Ask = yes{}
	testkit.HoldLock(t, w.StoreDir()) // it need not wait either
	e := w.Engine()
	e.DryRun = true
	p := w.Project(e, w.Git)
	at := func(rel string) string { return filepath.Join(w.Git.Root, rel) }

	before := everything(t, w.Git.Root, w.Home, w.Remote)
	check := func(name string, err error) {
		t.Helper()
		if err != nil {
			t.Errorf("%s: %v", name, err)
		}
		if d := testkit.Diff(before, everything(t, w.Git.Root, w.Home, w.Remote)); len(d) != 0 {
			t.Fatalf("%s changed:\n%s", name, strings.Join(d, "\n"))
		}
	}

	r, err := e.Save(p, "save")
	check("save", err)
	if !slices.Equal(r.Result.Changed, []string{"notes/a"}) || !slices.Equal(r.Result.New, []string{"notes/new"}) || !slices.Equal(r.Result.Deleted, []string{"AGENTS.md"}) || r.Made {
		t.Errorf("save: %+v", r)
	}
	r, err = e.Track([]string{at("more")})
	check("track", err)
	if !slices.Contains(r.Result.New, "more/x") {
		t.Errorf("track: %+v", r)
	}
	_, err = e.Untrack(at("notes"))
	check("untrack", err)
	if _, err = e.Untrack(at("more")); !errors.Is(err, engine.ErrNotTracked) {
		t.Errorf("untrack = %v, want ErrNotTracked", err)
	}
	check("untrack, not tracked", nil)
	back, err := e.Restore(p, engine.RestoreRequest{Paths: []string{""}})
	check("restore", err)
	if !slices.Equal(back.Restored, []string{"AGENTS.md", "notes/a"}) || !slices.Equal(back.Newer, []string{"notes/new"}) {
		t.Errorf("restore: %+v", back)
	}
	_, err = e.Relocate(w.Git.Key, w.Git.Root)
	check("relocate", err)
	_, err = e.Forget(p, true)
	check("forget", err)
	plan, err := e.PlanReset(true, false)
	check("plan reset", err)
	if !slices.ContainsFunc(plan.Projects, func(k engine.Known) bool { return k.Key == w.Git.Key }) {
		t.Errorf("plan reset: %+v", plan)
	}
	_, err = e.Reset(plan)
	check("reset", err)
	_, err = e.KeepMine(engine.Elsewhere{})
	check("keep mine", err)
	_, err = e.Publish()
	check("publish", err)
}

func TestKeepMine(t *testing.T) {
	t.Parallel()
	w := tracked(t)
	w.SaveElsewhere(w.Git, "notes/a", "from the desktop")
	w.Git.Write("notes/b", "b 2")
	if r := w.Save(w.Git); r.Push != history.UnknownSaves {
		t.Fatalf("Push = %v", r.Push)
	}
	e := w.Engine()
	told, err := e.Elsewhere()
	if err != nil || !slices.Equal(told.Keys, []string{w.Git.Key}) {
		t.Fatalf("Elsewhere = %+v, %v", told, err)
	}
	w.Git.Write("notes/b", "b 3")
	w.Save(w.Git)
	if _, err := e.KeepMine(told); err == nil {
		t.Error("KeepMine went on although there was another save")
	}
	if told, err = e.Elsewhere(); err != nil {
		t.Fatal(err)
	}
	r, err := e.KeepMine(told)
	if err != nil || r.Push != history.Pushed {
		t.Fatalf("KeepMine = %+v, %v", r, err)
	}
	w.WantSaved(w.Git, files{"AGENTS.md": "agents 1", "notes/a": "a 1", "notes/b": "b 3"})
	if got := testkit.Git(t, w.StoreDir(), "log", "-p", "main"); !strings.Contains(got, "+from the desktop") {
		t.Errorf("the other version is gone:\n%s", got)
	}
	if here, there := headOf(t, w), strings.TrimSpace(testkit.Git(t, w.Remote, "rev-parse", "main")); here != there {
		t.Error("not pushed")
	}
}

func TestReset(t *testing.T) {
	t.Parallel()
	w := tracked(t)
	w.Plain.Write("todo/x", "x 1")
	w.Track(w.Plain, "todo")
	plan, err := w.Engine().PlanReset(true, false)
	if err != nil {
		t.Fatal(err)
	}
	r, err := w.Engine().Reset(plan)
	if err != nil || !r.Emptied || len(r.Forgotten) != 2 || len(r.Failed) != 0 {
		t.Fatalf("Reset = %+v, %v", r, err)
	}
	if got := strings.TrimSpace(testkit.Git(t, w.Remote, "rev-list", "--count", "main")); got != "1" {
		t.Errorf("%s saves left on the remote", got)
	}
	if got := testkit.Git(t, w.Remote, "ls-tree", "-r", "main"); got != "" {
		t.Errorf("left on the remote: %s", got)
	}
}

func TestUntrackSaysWhatStaysHidden(t *testing.T) {
	t.Parallel()
	w := tracked(t)
	for rel, hidden := range map[string]bool{"notes/a": true, "AGENTS.md": false} {
		r, err := w.Engine().Untrack(filepath.Join(w.Git.Root, rel))
		if err != nil || r.StillHidden != hidden {
			t.Errorf("Untrack(%s): StillHidden = %v, %v", rel, r.StillHidden, err)
		}
	}
}

func TestOldLinks(t *testing.T) {
	t.Parallel()
	w := tracked(t)
	link := func(to, rel string) {
		t.Helper()
		if err := os.MkdirAll(filepath.Dir(filepath.Join(w.Git.Root, rel)), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink(to, filepath.Join(w.Git.Root, rel)); err != nil {
			t.Fatal(err)
		}
	}
	link("/gone/.aimd/store/repos/"+w.Git.Key+"/CLAUDE.md", "CLAUDE.md")
	link(filepath.Join(w.StoreDir(), "anything"), "docs/deep/x")
	link("notes/a", "mine")
	link("/elsewhere/repos/"+w.Git.Key+"/other", "also-mine")
	e := w.Engine()
	got, err := e.OldLinks(w.Project(e, w.Git))
	if want := []string{"CLAUDE.md", "docs/deep/x"}; err != nil || !slices.Equal(got, want) {
		t.Errorf("OldLinks = %q, %v, want %q", got, err, want)
	}
}

func TestRestoreSaysWhenItWasSaved(t *testing.T) {
	t.Parallel()
	w := tracked(t)
	w.Git.Remove("notes/a")
	r := restore(t, w, "")
	if d := time.Since(r.When); d < 0 || d > time.Hour {
		t.Errorf("When = %v", r.When)
	}
	if r.Backup != "" {
		t.Errorf("Backup = %s, but nothing was replaced", r.Backup)
	}
}
