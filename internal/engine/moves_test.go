package engine_test

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/CyberSecAuto-Labs/aimd/internal/capture"
	"github.com/CyberSecAuto-Labs/aimd/internal/engine"
	"github.com/CyberSecAuto-Labs/aimd/internal/history"
	"github.com/CyberSecAuto-Labs/aimd/internal/testkit"
)

func moveIn(t *testing.T, f *testkit.Folder, from, to string) {
	t.Helper()
	to = filepath.Join(f.Root, to)
	if err := os.MkdirAll(filepath.Dir(to), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(filepath.Join(f.Root, from), to); err != nil {
		t.Fatal(err)
	}
}

// follows answers only the question about moved files, and counts the others.
type follows struct {
	answer, answered bool

	moves []engine.Move
	other []string
}

func (a *follows) Moved(m engine.Move) (follow, answered bool) {
	a.moves = append(a.moves, m)
	return a.answer, a.answered
}

func (a *follows) Secret(path string) (save, answered bool) {
	a.other = append(a.other, path)
	return false, false
}

func (a *follows) Deletions(paths []string) (record, answered bool) {
	a.other = append(a.other, paths...)
	return false, false
}

var toIdeas = []engine.Move{{From: history.Tracked{Path: "notes", Dir: true}, To: history.Tracked{Path: "ideas", Dir: true}}}

func TestRenamedFolderIsNoticed(t *testing.T) {
	t.Parallel()
	w := tracked(t)
	moveIn(t, w.Git, "notes", "ideas")
	w.Git.Write("ideas/b", "edited afterwards")
	for range 2 { // it does not get lost
		r := w.Save(w.Git)
		if !slices.Equal(r.Moves, toIdeas) || r.Made {
			t.Fatalf("report = %+v", r)
		}
		if r.Result.Held["notes/a"] != capture.Moved || r.Result.Held["notes/b"] != capture.Moved || len(r.Result.Held) != 2 {
			t.Errorf("held = %v", r.Result.Held)
		}
	}
	w.WantSaved(w.Git, trackedFiles)
	e := w.Engine()
	if st, err := e.Status(w.Project(e, w.Git)); err != nil || !slices.Equal(st.Moves, toIdeas) || len(st.Deleted) != 0 || st.Clean() {
		t.Errorf("status = %+v, %v", st, err)
	}
	// Put back, it is as if nothing had happened.
	moveIn(t, w.Git, "ideas", "notes")
	if r := w.Save(w.Git); len(r.Moves) != 0 || len(r.Result.Held) != 0 {
		t.Errorf("report = %+v", r)
	}
}

func TestRenamedFolderIsFollowed(t *testing.T) {
	t.Parallel()
	w := tracked(t)
	moveIn(t, w.Git, "notes", "ideas")
	w.Git.Write("ideas/c", "new")
	ask := &follows{answer: true, answered: true}
	w.Ask = ask

	e := w.Engine()
	e.DryRun = true
	before := w.Git.Snapshot()
	r, err := e.Save(w.Project(e, w.Git), "save")
	if err != nil || !slices.Equal(r.Followed, toIdeas) {
		t.Fatalf("dry run = %+v, %v", r, err)
	}
	if d := testkit.Diff(before, w.Git.Snapshot()); len(d) != 0 {
		t.Errorf("the dry run changed %q", d)
	}

	r = w.Save(w.Git)
	if !slices.Equal(r.Followed, toIdeas) || len(r.Moves) != 0 || len(r.Result.Held) != 0 || !r.Made {
		t.Errorf("report = %+v", r)
	}
	if !slices.Equal(ask.moves, slices.Concat(toIdeas, toIdeas)) || len(ask.other) != 0 {
		t.Errorf("asked %+v, and about %q", ask.moves, ask.other)
	}
	w.WantSaved(w.Git, files{"AGENTS.md": "agents 1", "ideas/a": "a 1", "ideas/b": "b 1", "ideas/c": "new"})
	if seen := testkit.WouldAdd(t, w.Git.Root); !slices.Equal(seen, []string{"src/main.go"}) {
		t.Errorf("git would add %q", seen)
	}
	if exclude := w.Git.Read(".git/info/exclude"); strings.Contains(exclude, "notes") {
		t.Errorf("the old name is still hidden:\n%s", exclude)
	}
	w.Git.Write("ideas/a", "a 2")
	if r := w.Save(w.Git); !r.Made || len(r.Moves)+len(r.Followed) != 0 {
		t.Errorf("the next save = %+v", r)
	}
}

// An editor or an agent may write under the old name again.
func TestOldNameIsUsedAgain(t *testing.T) {
	t.Parallel()
	w := tracked(t)
	moveIn(t, w.Git, "notes", "ideas")
	w.Git.Write("notes/late", "new")
	both := []engine.Move{{From: toIdeas[0].From, To: toIdeas[0].To, Both: true}}
	for range 2 {
		if r := w.Save(w.Git); !slices.Equal(r.Moves, both) {
			t.Fatalf("moves = %+v", r.Moves)
		}
	}
	w.Ask = &follows{answer: true, answered: true}
	w.Save(w.Git)
	w.WantSaved(w.Git, files{"AGENTS.md": "agents 1", "ideas/a": "a 1", "ideas/b": "b 1", "notes/late": "new"})
	if seen := testkit.WouldAdd(t, w.Git.Root); !slices.Equal(seen, []string{"src/main.go"}) {
		t.Errorf("git would add %q", seen)
	}
}

func TestRenameIsNotFollowed(t *testing.T) {
	t.Parallel()
	for name, answered := range map[string]bool{"refused": true, "left open": false} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			w := tracked(t)
			moveIn(t, w.Git, "notes", "ideas")
			ask := &follows{answered: answered}
			w.Ask = ask
			r := w.Save(w.Git)
			if len(r.Followed) != 0 || r.Made {
				t.Errorf("report = %+v", r)
			}
			// Somebody who does not want to follow is asked what else it was.
			if answered != slices.Equal(ask.other, []string{"notes/a", "notes/b"}) || answered == (len(r.Moves) == 1) {
				t.Errorf("also asked about %q; moves = %v", ask.other, r.Moves)
			}
		})
	}
}

func TestMovesThatAreFollowed(t *testing.T) {
	t.Parallel()
	for name, c := range map[string]struct{ from, to, want string }{
		"file, renamed":         {"AGENTS.md", "CLAUDE.md", "CLAUDE.md"},
		"file, moved":           {"AGENTS.md", "docs/AGENTS.md", "docs/AGENTS.md"},
		"folder, moved":         {"notes", "docs/private/notes", "docs/private/notes"},
		"into a tracked folder": {"AGENTS.md", "notes/AGENTS.md", ""},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			w := tracked(t)
			w.Ask = &follows{answer: true, answered: true}
			moveIn(t, w.Git, c.from, c.to)
			r := w.Save(w.Git)
			if c.want == "" {
				if len(r.Followed) != 0 || w.Saved(w.Git)[c.to] == "" {
					t.Errorf("report = %+v", r)
				}
				return
			}
			if len(r.Followed) != 1 || r.Followed[0].To.Path != c.want || r.Followed[0].From.Path != c.from {
				t.Fatalf("followed = %+v", r.Followed)
			}
			if saved := w.Saved(w.Git); len(saved) != len(trackedFiles) {
				t.Errorf("saved = %q", saved)
			}
			if seen := testkit.WouldAdd(t, w.Git.Root); !slices.Equal(seen, []string{"src/main.go"}) {
				t.Errorf("git would add %q", seen)
			}
		})
	}
}

// What was decided about single files moves along.
func TestFollowKeepsDecisions(t *testing.T) {
	t.Parallel()
	w := testkit.NewWorld(t)
	w.Git.Write("docs/notes/a", "a")
	w.Git.Write("docs/notes/own", "not saved")
	w.Git.Write("docs/notes/.env", "TOKEN")
	w.Git.Write("docs/notes/key.pem", "x")
	w.Ask = decides{"docs/notes/.env": true, "docs/notes/key.pem": false}
	w.Track(w.Git, "docs/notes")
	if _, err := w.Engine().Untrack(filepath.Join(w.Git.Root, "docs/notes/own")); err != nil {
		t.Fatal(err)
	}
	moveIn(t, w.Git, "docs", "papers")
	w.Ask = nil
	w.Save(w.Git) // as the background service
	ask := &follows{answer: true, answered: true}
	w.Ask = ask
	if r := w.Save(w.Git); len(r.Followed) != 1 {
		t.Fatalf("report = %+v", r)
	}
	if len(ask.other) != 0 {
		t.Errorf("asked again about %q", ask.other)
	}
	w.WantSaved(w.Git, files{"papers/notes/a": "a", "papers/notes/.env": "TOKEN"})
}

type decides map[string]bool

func (d decides) Secret(path string) (save, answered bool) { save, answered = d[path]; return }
func (decides) Deletions([]string) (record, answered bool) { return false, false }
func (decides) Moved(engine.Move) (follow, answered bool)  { return false, false }

// Taking a file out of a folder is often meant to show it.
func TestFileTakenOutOfAFolder(t *testing.T) {
	t.Parallel()
	w := tracked(t)
	w.Git.Write("notes/c", "c 1")
	w.Save(w.Git)
	moveIn(t, w.Git, "notes/a", "docs/a")
	if r := w.Save(w.Git); len(r.Moves)+len(r.Result.Held) != 0 {
		t.Errorf("report = %+v", r)
	}
}

func TestNoMoves(t *testing.T) {
	t.Parallel()
	for name, change := range map[string]func(t *testing.T, f *testkit.Folder){
		"deleted": func(_ *testing.T, f *testkit.Folder) { f.Remove("notes") },
		"another file is alike": func(_ *testing.T, f *testkit.Folder) {
			f.Write("src/other.md", "agents 1")
			f.Remove("AGENTS.md")
		},
		"copied": func(_ *testing.T, f *testkit.Folder) { f.Write("ideas/a", "a 1"); f.Write("ideas/b", "b 1") },
		"other content": func(_ *testing.T, f *testkit.Folder) {
			f.Remove("notes")
			f.Write("ideas/a", "x")
			f.Write("ideas/b", "y")
		},
		"ignored by the project": func(t *testing.T, f *testkit.Folder) {
			f.Write(".gitignore", "ideas/\n")
			moveIn(t, f, "notes", "ideas")
		},
		"out of the project": func(t *testing.T, f *testkit.Folder) { moveIn(t, f, "notes", "../ideas") },
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			w := tracked(t)
			change(t, w.Git)
			if r := w.Save(w.Git); len(r.Moves) != 0 {
				t.Errorf("moves = %+v", r.Moves)
			}
		})
	}
}
