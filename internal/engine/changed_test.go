package engine_test

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/CyberSecAuto-Labs/aimd/internal/engine"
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
	told("relocate", true, func(e *engine.Engine) { _, err := e.Relocate(w.Git.Key, "."); must(err) })
	told("remove", true, func(e *engine.Engine) { _, err := e.Forget(engine.Project{Key: w.Git.Key}, true); must(err) })
}
