package engine_test

import (
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/CyberSecAuto-Labs/aimd/internal/engine"
	"github.com/CyberSecAuto-Labs/aimd/internal/lock"
	"github.com/CyberSecAuto-Labs/aimd/internal/projfs"
	"github.com/CyberSecAuto-Labs/aimd/internal/testkit"
)

// A tracked folder that is missing may be a drive, also if its parent is tracked now.
func TestTrackingAParentKeepsAMissingFolder(t *testing.T) {
	t.Parallel()
	w := testkit.NewWorld(t)
	w.Git.Write("notes/mount/a", "1")
	w.Track(w.Git, "notes/mount")
	away := filepath.Join(filepath.Dir(w.Git.Root), "away")
	rename(t, filepath.Join(w.Git.Root, "notes/mount"), away)
	w.Git.Write("notes/b", "1")
	w.Track(w.Git, "notes")
	for range 2 {
		w.WantSaved(w.Git, files{"notes/mount/a": "1", "notes/b": "1"})
		if r := w.Save(w.Git); len(r.Result.Held) != 1 || len(r.Result.Deleted) != 0 {
			t.Errorf("save = %+v", r.Result)
		}
	}
	rename(t, away, filepath.Join(w.Git.Root, "notes/mount"))
	w.Git.Write("notes/mount/a", "2")
	if r := w.Save(w.Git); len(r.Result.Held) != 0 {
		t.Errorf("save = %+v", r.Result)
	}
	w.WantSaved(w.Git, files{"notes/mount/a": "2", "notes/b": "1"})
	// Both are tracked, but the folder is still a part of its parent.
	if _, err := w.Engine().Untrack(filepath.Join(w.Git.Root, "notes/mount")); err != nil {
		t.Fatal(err)
	}
	w.Git.Write("notes/mount/a", "3")
	w.Save(w.Git)
	w.WantSaved(w.Git, files{"notes/mount/a": "2", "notes/b": "1"}) // the last version stays
}

// A folder in the way of a file that was never here is no answer about that file.
func TestUnrestoredFileBehindAFolder(t *testing.T) {
	t.Parallel()
	w := testkit.NewWorld(t)
	w.Git.Write("x/n", "1")
	w.Track(w.Git, "x/n")
	rename(t, w.Git.Root, w.Git.Root+"-old")
	testkit.Git(t, filepath.Dir(w.Git.Root), "init", "-q", "-b", "main", w.Git.Root)
	testkit.Git(t, w.Git.Root, "remote", "add", "origin", "https://example.com/me/app.git")
	if err := os.RemoveAll(w.Git.Root + "-old"); err != nil {
		t.Fatal(err)
	}
	if _, err := w.Engine().Relocate(w.Git.Key, w.Git.Root); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(w.Git.Root, "x/n"), 0o755); err != nil {
		t.Fatal(err)
	}
	w.Save(w.Git)
	w.Git.Remove("x/n")
	if r := w.Save(w.Git); len(r.Result.Deleted) != 0 {
		t.Errorf("save = %+v", r.Result)
	}
	w.WantSaved(w.Git, files{"x/n": "1"})
}

// A late edit that cannot be saved any more must not stop the saves of other files.
func TestLateEditOfAFileThatIsAFolderNow(t *testing.T) {
	t.Parallel()
	w := tracked(t)
	w.Git.Write("notes/a", "edit")
	w.Save(w.Git)
	path := filepath.Join(w.Git.Root, "notes/a")
	editor, err := os.OpenFile(path, os.O_APPEND|os.O_WRONLY, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = editor.Close() }()
	w.Git.Write("notes/a", "edit 2")
	restore(t, w, "", "notes/a")
	w.Git.Remove("notes/a")
	w.Save(w.Git)
	w.Git.Write("notes/a/n", "1")
	w.Save(w.Git)
	if _, err := editor.WriteString("late"); err != nil {
		t.Fatal(err)
	}
	w.Git.Write("notes/b", "b 2")
	r := w.Save(w.Git)
	if len(r.Kept) != 1 || r.Kept[0].Note.Path != "notes/a" {
		t.Errorf("kept = %+v", r.Kept)
	}
	w.WantSaved(w.Git, files{"AGENTS.md": "agents 1", "notes/a/n": "1", "notes/b": "b 2"})
}

// On macOS, notes/a and notes/A are one file.
func TestUntrackedUnderAnotherSpelling(t *testing.T) {
	t.Parallel()
	if !projfs.FoldsNames {
		t.Skip("names differ here")
	}
	w := tracked(t)
	version := headOf(t, w)
	if _, err := w.Engine().Untrack(filepath.Join(w.Git.Root, "notes/a")); err != nil {
		t.Fatal(err)
	}
	rename(t, filepath.Join(w.Git.Root, "notes/a"), filepath.Join(w.Git.Root, "notes/A"))
	w.Git.Write("notes/A", "own")
	r, err := restoreIn(w, w.Engine(), w.Git, version, "notes")
	if err != nil || len(r.Restored) != 0 || w.Git.Read("notes/A") != "own" {
		t.Errorf("restored = %q, %v; the file is %q", r.Restored, err, w.Git.Read("notes/A"))
	}
	// Tracked again under the new name, it is saved.
	w.Track(w.Git, "notes/A")
	w.WantSaved(w.Git, files{"AGENTS.md": "agents 1", "notes/A": "own", "notes/b": "b 1"})
	w.Git.Write("notes/A", "own 2")
	w.Save(w.Git)
	w.WantSaved(w.Git, files{"AGENTS.md": "agents 1", "notes/A": "own 2", "notes/b": "b 1"})
}

// One project that cannot be read must not stop the others.
func TestProjectsWithADamagedOne(t *testing.T) {
	t.Parallel()
	w := tracked(t)
	id := strings.TrimSpace(testkit.Git(t, w.StoreDir(), "rev-parse", "main:projects/"+w.Git.Key+"/project.json"))
	if err := os.Remove(filepath.Join(w.StoreDir(), ".git/objects", id[:2], id[2:])); err != nil {
		t.Fatal(err)
	}
	known, err := w.Engine().Projects()
	if err != nil || len(known) != 2 {
		t.Fatalf("Projects = %+v, %v", known, err)
	}
	for _, k := range known {
		if damaged := k.Key == w.Git.Key; (k.Problem != nil) != damaged || k.Root == "" || damaged && errors.Is(k.Problem, engine.ErrNotTracked) {
			t.Errorf("%s at %q: %v", k.Key, k.Root, k.Problem)
		}
	}
}

// Half a folder from one version and half from another helps nobody.
func TestRestoreReadsEverythingFirst(t *testing.T) {
	t.Parallel()
	w := tracked(t)
	version := headOf(t, w)
	id := strings.TrimSpace(testkit.Git(t, w.StoreDir(), "rev-parse", "main:projects/"+w.Git.Key+"/files/notes/b"))
	w.Git.Write("notes/a", "a 2")
	w.Git.Write("notes/b", "b 2")
	w.Save(w.Git)
	if err := os.Remove(filepath.Join(w.StoreDir(), ".git/objects", id[:2], id[2:])); err != nil {
		t.Fatal(err)
	}
	for _, dry := range []bool{true, false} {
		e := w.Engine()
		e.DryRun = dry
		if r, err := restoreIn(w, e, w.Git, version, "notes"); err == nil {
			t.Errorf("restore = %+v", r)
		}
	}
	if a, b := w.Git.Read("notes/a"), w.Git.Read("notes/b"); a != "a 2" || b != "b 2" {
		t.Errorf("the files are %q and %q", a, b)
	}
}

// A watcher that starts during a reset would save projects that are being forgotten.
func TestNoWatcherStartsDuringAReset(t *testing.T) {
	t.Parallel()
	w := tracked(t)
	e := w.Engine()
	plan, err := e.PlanReset(false, false)
	if err != nil {
		t.Fatal(err)
	}
	var during []bool
	e.Step = func(string) error {
		running, err := lock.WatchRunning(w.StoreDir())
		if err != nil {
			t.Error(err)
		}
		during = append(during, running)
		return nil
	}
	if _, err := e.Reset(plan); err != nil {
		t.Fatal(err)
	}
	if len(during) == 0 || slices.Contains(during, false) {
		t.Errorf("a watcher could start: %v", during)
	}
	presence, err := lock.AcquireWatchPresence(w.StoreDir())
	if err != nil {
		t.Fatal(err)
	}
	_ = presence.Release()
}
