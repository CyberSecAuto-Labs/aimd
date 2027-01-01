package engine_test

import (
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/CyberSecAuto-Labs/aimd/internal/engine"
	"github.com/CyberSecAuto-Labs/aimd/internal/history"
	"github.com/CyberSecAuto-Labs/aimd/internal/home"
	"github.com/CyberSecAuto-Labs/aimd/internal/testkit"
)

// A running watcher hears about everything that changes what it has to watch.
func TestTellsAWatcher(t *testing.T) {
	w := testkit.NewWorld(t)
	t.Chdir(w.Git.Root)
	w.Git.Write("AGENTS.md", "1")
	w.Git.Write("notes/a", "1")
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	told := func(what string, want bool, do func(e *engine.Engine)) {
		t.Helper()
		path := home.ChangedPath(w.Home)
		if err := os.Remove(path); err != nil && !os.IsNotExist(err) {
			t.Fatal(err)
		}
		do(w.Engine())
		if _, err := os.Stat(path); (err == nil) != want {
			t.Errorf("%s: told = %v, want %v", what, err == nil, want)
		}
	}
	track := func(e *engine.Engine) { _, err := e.Track([]string{"AGENTS.md", "notes"}); must(err) }
	told("track, dry run", false, func(e *engine.Engine) { e.DryRun = true; track(e) })
	told("track", true, track)
	w.Git.Write("AGENTS.md", "2")
	told("save", false, func(e *engine.Engine) { _, err := e.Save(w.Project(e, w.Git), "save"); must(err) })
	told("track again", false, track)
	told("untrack", true, func(e *engine.Engine) { _, err := e.Untrack("AGENTS.md"); must(err) })
	w.Git.Remove("AGENTS.md")
	told("restore of something untracked", true, func(e *engine.Engine) {
		log, err := e.Store.Log(w.Git.Key, "AGENTS.md", 0)
		must(err)
		_, err = e.Restore(w.Project(e, w.Git), engine.RestoreRequest{Paths: []string{"AGENTS.md"}, Version: string(log[1].ID)})
		must(err)
	})
	moved := filepath.Join(filepath.Dir(w.Git.Root), "moved")
	must(os.Rename(w.Git.Root, moved))
	t.Chdir(moved)
	relocate := func(e *engine.Engine) { _, err := e.Relocate(w.Git.Key, "."); must(err) }
	told("relocate, dry run", false, func(e *engine.Engine) { e.DryRun = true; relocate(e) })
	told("relocate", true, relocate)
	told("relocate again", false, relocate)
	// Another clone at the same place.
	t.Chdir(filepath.Dir(moved))
	must(os.Rename(moved, moved+"-old"))
	testkit.Git(t, ".", "clone", "-q", moved+"-old", moved)
	testkit.Git(t, moved, "remote", "set-url", "origin", testkit.Git(t, moved+"-old", "remote", "get-url", "origin"))
	must(os.RemoveAll(moved + "-old"))
	t.Chdir(moved)
	told("relocate to another folder at the same place", true, relocate)
	told("remove, dry run", false, func(e *engine.Engine) {
		e.DryRun = true
		_, err := e.Forget(engine.Project{Key: w.Git.Key}, true)
		must(err)
	})
	told("remove", true, func(e *engine.Engine) { _, err := e.Forget(engine.Project{Key: w.Git.Key}, true); must(err) })
}

// In a fresh clone, tracked files are missing until `aimd restore`. A save before that,
// by a watcher, must not take even a single one for deleted.
func TestRelocatedFilesAreNotDeleted(t *testing.T) {
	for _, settled := range []string{"restore", "answer"} {
		w := testkit.NewWorld(t)
		w.Git.Write("AGENTS.md", "1")
		w.Track(w.Git, "AGENTS.md")
		want := map[string]string{"AGENTS.md": "1"}
		origin := testkit.Git(t, w.Git.Root, "remote", "get-url", "origin")
		if err := os.Rename(w.Git.Root, w.Git.Root+"-old"); err != nil {
			t.Fatal(err)
		}
		testkit.Git(t, filepath.Dir(w.Git.Root), "clone", "-q", w.Git.Root+"-old", w.Git.Root)
		testkit.Git(t, w.Git.Root, "remote", "set-url", "origin", origin)
		if err := os.RemoveAll(w.Git.Root + "-old"); err != nil {
			t.Fatal(err)
		}
		e := w.Engine()
		if _, err := e.Relocate(w.Git.Key, w.Git.Root); err != nil {
			t.Fatal(err)
		}
		e.Ask = nil
		for range 2 {
			r, err := e.Save(w.Project(e, w.Git), "save")
			if err != nil || len(r.Result.Deleted) > 0 || len(r.Result.Held) != 1 {
				t.Fatalf("save = %+v, %v", r.Result, err)
			}
			w.WantSaved(w.Git, want)
		}
		if settled == "restore" {
			if r, err := e.Restore(w.Project(e, w.Git), engine.RestoreRequest{}); err != nil || len(r.Restored) != 1 {
				t.Fatalf("restore = %+v, %v", r, err)
			}
			w.Save(w.Git)
			// From now on, one missing file is an ordinary deletion again.
			w.Git.Remove("AGENTS.md")
			if _, err := e.Save(w.Project(e, w.Git), "save"); err != nil {
				t.Fatal(err)
			}
		} else {
			e.Ask = yes{}
			if _, err := e.Save(w.Project(e, w.Git), "save"); err != nil {
				t.Fatal(err)
			}
		}
		w.WantSaved(w.Git, map[string]string{})
		rec, err := home.LoadRecord(w.Home)
		if err != nil || rec.Projects[w.Git.Key].Unrestored {
			t.Errorf("%s: still waiting for a restore: %+v, %v", settled, rec, err)
		}
	}
}

// A computer that loses power, or a service that is killed, can leave git's lock files
// in the store. They must not stop saves and pushes for good.
func TestSaveAfterGitWasKilled(t *testing.T) {
	w := testkit.NewWorld(t)
	w.Git.Write("AGENTS.md", "1")
	w.Track(w.Git, "AGENTS.md")
	old := time.Now().Add(-time.Minute)
	for _, name := range []string{"index.lock", "refs/heads/main.lock", "refs/aimd/remote/main.lock"} {
		p := filepath.Join(w.StoreDir(), ".git", name)
		if err := os.WriteFile(p, nil, 0o600); err != nil {
			t.Fatal(err)
		}
		if err := os.Chtimes(p, old, old); err != nil {
			t.Fatal(err)
		}
		w.Git.Write("AGENTS.md", name)
		e := w.Engine()
		if r, err := e.Save(w.Project(e, w.Git), "save"); err != nil || r.Push != history.Pushed {
			t.Errorf("after %s: %+v, %v", name, r, err)
		}
	}
}
