package engine_test

import (
	"errors"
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

// The private repository was empty when aimd was set up with it, but it is the one the
// project is pushed to.
func TestProjectOfThePrivateRepositoryIsRefused(t *testing.T) {
	t.Parallel()
	w := testkit.NewWorld(t)
	w.Git.Write("AGENTS.md", "x")
	testkit.Git(t, w.Git.Root, "remote", "set-url", "origin", w.Remote)
	_, err := w.Engine().Track([]string{filepath.Join(w.Git.Root, "AGENTS.md")})
	if !errors.Is(err, engine.ErrRefusedPlace) {
		t.Fatalf("Track = %v, want ErrRefusedPlace", err)
	}
	if out := testkit.Git(t, w.Remote, "for-each-ref"); out != "" {
		t.Errorf("something was pushed: %s", out)
	}
}

// startFresh gives the world a new aimd folder and private repository, as after moving
// the old one away. The project still has the old one's lines.
func startFresh(t *testing.T, w *testkit.World) {
	t.Helper()
	w.Home, w.Remote = filepath.Join(filepath.Dir(w.Home), "aimd2"), testkit.NewRemote(t)
	if _, err := history.Init(w.StoreDir(), w.Remote); err != nil {
		t.Fatal(err)
	}
}

func TestFilesOfAnotherAimdStayHidden(t *testing.T) {
	t.Parallel()
	w := tracked(t)
	startFresh(t, w)
	r := w.Track(w.Git, "AGENTS.md")
	if seen := testkit.WouldAdd(t, w.Git.Root); !slices.Equal(seen, []string{"src/main.go"}) {
		t.Errorf("git would add %q after track", seen)
	}
	if !slices.ContainsFunc(r.Warnings, func(s string) bool { return strings.Contains(s, "notes") }) {
		t.Errorf("track does not mention what it left hidden: %q", r.Warnings)
	}
	w.Git.Write("AGENTS.md", "again")
	w.Save(w.Git)
	if seen := testkit.WouldAdd(t, w.Git.Root); !slices.Equal(seen, []string{"src/main.go"}) {
		t.Errorf("git would add %q after save", seen)
	}

	// Only the user can say that they need not be hidden any more.
	if _, err := w.Engine().Untrack(filepath.Join(w.Git.Root, "notes")); !errors.Is(err, engine.ErrNotTracked) {
		t.Fatalf("Untrack = %v, want ErrNotTracked", err)
	}
	if seen := testkit.WouldAdd(t, w.Git.Root); !slices.Contains(seen, "notes/a") {
		t.Errorf("git would add %q after untrack, want notes/a among them", seen)
	}
	if r := w.Save(w.Git); len(r.Warnings) != 0 {
		t.Errorf("save still warns: %q", r.Warnings)
	}
}

// What this aimd hid itself is shown again even if it was stopped in between.
func TestStoppedUntrackIsFinishedByASave(t *testing.T) {
	t.Parallel()
	w := tracked(t)
	e := w.Engine()
	e.Step = func(name string) error {
		if name == "committed" {
			return errors.New("stopped")
		}
		return nil
	}
	if _, err := e.Untrack(filepath.Join(w.Git.Root, "notes")); err == nil {
		t.Fatal("untrack was not stopped")
	}
	w.Save(w.Git)
	if seen := testkit.WouldAdd(t, w.Git.Root); !slices.Contains(seen, "notes/a") {
		t.Errorf("git would add %q, want notes/a among them", seen)
	}
}

// The store must not mix the files of two repositories.
func TestOriginChangesDuringSave(t *testing.T) {
	t.Parallel()
	w := testkit.NewWorld(t)
	testkit.Git(t, w.Git.Root, "remote", "remove", "origin")
	w.Git.Write("a", "v1")
	w.Git.Key = "" // it has no remote, so the key comes from the folder
	w.Track(w.Git, "a")
	testkit.Git(t, w.Git.Root, "remote", "add", "origin", "https://example.com/me/one.git")
	w.Save(w.Git)
	e := w.Engine()
	e.Step = func(name string) error {
		if name == "hidden" {
			testkit.Git(t, w.Git.Root, "remote", "set-url", "origin", "https://example.com/me/two.git")
			w.Git.Write("a", "of another project")
		}
		return nil
	}
	if _, err := e.Save(w.Project(e, w.Git), "save"); !errors.Is(err, engine.ErrMoved) {
		t.Errorf("Save = %v, want ErrMoved", err)
	}
	w.WantSaved(w.Git, map[string]string{"a": "v1"})
}

func TestPreviewTellsWhatGitSees(t *testing.T) {
	t.Parallel()
	w := tracked(t)
	w.Git.Write(".gitignore", "!notes/\n")
	w.Git.Write("more", "x")
	e := w.Engine()
	e.DryRun = true
	r, err := e.Save(w.Project(e, w.Git), "save")
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(r.Visible, []string{"notes"}) {
		t.Errorf("a save would find %q visible, want notes", r.Visible)
	}
	// What is not hidden yet only because nothing was tracked so far is no news.
	if r, err = e.Track([]string{filepath.Join(w.Git.Root, "more")}); err != nil {
		t.Fatal(err)
	}
	if slices.Contains(r.Visible, "more") {
		t.Errorf("a track would find %q visible", r.Visible)
	}
}

// Another repository around a tracked file shows it in its own git.
func TestNestedRepositoryAroundTrackedFiles(t *testing.T) {
	t.Parallel()
	for _, path := range []string{"docs/CLAUDE.md", "docs"} {
		t.Run(path, func(t *testing.T) {
			t.Parallel()
			w := testkit.NewWorld(t)
			w.Git.Write("docs/CLAUDE.md", "x")
			w.Track(w.Git, path)
			testkit.Git(t, filepath.Join(w.Git.Root, "docs"), "init", "-q")
			r := w.Save(w.Git)
			if r.Result.Skipped["docs"] != capture.NestedRepo {
				t.Fatalf("skipped = %v", r.Result.Skipped)
			}
			if !slices.Equal(r.Exposed, []string{"docs"}) {
				t.Errorf("exposed = %q, want docs", r.Exposed)
			}
			e := w.Engine()
			st, err := e.Status(w.Project(e, w.Git))
			if err != nil || !slices.Equal(st.Exposed, []string{"docs"}) {
				t.Errorf("status: exposed = %q, %v", st.Exposed, err)
			}
		})
	}
	// One that was there when its folder was tracked is none of our business.
	w := testkit.NewWorld(t)
	w.Git.Write("docs/a", "x")
	if err := os.MkdirAll(filepath.Join(w.Git.Root, "docs/tool"), 0o755); err != nil {
		t.Fatal(err)
	}
	testkit.Git(t, filepath.Join(w.Git.Root, "docs/tool"), "init", "-q")
	if r := w.Track(w.Git, "docs"); len(r.Exposed) != 0 {
		t.Errorf("exposed = %q", r.Exposed)
	}
}

func TestRefusedFileInAPlainFolderStaysOutOfSearch(t *testing.T) {
	t.Parallel()
	w := testkit.NewWorld(t)
	w.Ask = no{}
	w.Plain.Write("notes/a", "findme")
	w.Plain.Write("notes/server.pem", "findme")
	w.Track(w.Plain, "notes")
	if got := testkit.Search(t, w.Plain.Root, "findme"); !slices.Equal(got, []string{"notes/a"}) {
		t.Errorf("search finds %q, want only notes/a", got)
	}
}

// no refuses everything.
type no struct{}

func (no) Secret(string) (save, answered bool)        { return false, true }
func (no) Deletions([]string) (record, answered bool) { return false, true }
func (no) Moved(engine.Move) (follow, answered bool)  { return false, true }
