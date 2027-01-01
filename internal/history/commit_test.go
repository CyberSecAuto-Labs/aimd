package history_test

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/CyberSecAuto-Labs/aimd/internal/history"
	"github.com/CyberSecAuto-Labs/aimd/internal/testkit"
)

func TestCommitHoldsOnlyItsProject(t *testing.T) {
	t.Parallel()
	s := newStore(t, testkit.NewRemote(t))
	save(t, s, "other", map[string]string{"b": "other"})
	if err := s.RefreshCopies(); err != nil {
		t.Fatal(err)
	}
	// Somebody staged a change to the other project by hand.
	if err := os.WriteFile(filepath.Join(s.Dir(), "projects/other/files/b"), []byte("staged"), 0o600); err != nil {
		t.Fatal(err)
	}
	testkit.Git(t, s.Dir(), "add", "projects")

	save(t, s, key, map[string]string{"a": "mine"})
	wantFiles(t, s.Dir(), "other", map[string]string{"b": "other"})
	wantFiles(t, s.Dir(), key, map[string]string{"a": "mine"})
}

func TestCommitKeepsRawBytes(t *testing.T) {
	t.Parallel()
	s := newStore(t, testkit.NewRemote(t))
	files := map[string]string{
		"notes/.gitattributes": "* text eol=lf\n*.x filter=nope\n",
		"notes/.gitignore":     "*\n",
		"notes/crlf.md":        "a\r\nb\r\n",
		"notes/empty":          "",
		"notes/bin":            "\x00\x01\xff",
	}
	save(t, s, key, files)
	wantFiles(t, s.Dir(), key, files)
	if err := s.RefreshCopies(); err != nil {
		t.Fatal(err)
	}
	for p, want := range files {
		if got, err := os.ReadFile(filepath.Join(s.Dir(), "projects", key, "files", p)); err != nil || string(got) != want {
			t.Errorf("readable copy of %s = %q, %v", p, got, err)
		}
	}
	if st := testkit.Git(t, s.Dir(), "status", "--porcelain"); st != "" {
		t.Errorf("store is not clean:\n%s", st)
	}
}

func TestCommitUnchangedMakesNone(t *testing.T) {
	t.Parallel()
	s := newStore(t, testkit.NewRemote(t))
	files := map[string]string{"a": "1", "b": "2"}
	id := save(t, s, key, files)
	got, made, err := s.Commit(change(t, s, key, files))
	if err != nil || made || got != id {
		t.Errorf("Commit = %s, %v, %v; want %s, false", got, made, err, id)
	}
	if tip := strings.TrimSpace(testkit.Git(t, s.Dir(), "rev-parse", "refs/heads/main")); tip != string(id) {
		t.Errorf("the branch is at %s, want %s", tip, id)
	}
}

func TestCommitIgnoresTheOrderOfPaths(t *testing.T) {
	t.Parallel()
	s := newStore(t, testkit.NewRemote(t))
	c := change(t, s, key, map[string]string{"a": "1"})
	c.Info.Tracked = []history.Tracked{{Path: "b"}, {Path: "a"}}
	c.Info.Except = []string{"d", "c"}
	id, _, err := s.Commit(c)
	if err != nil {
		t.Fatal(err)
	}
	c.Info.Tracked = []history.Tracked{{Path: "a"}, {Path: "b"}}
	c.Info.Except = []string{"c", "d"}
	c.Parent = id
	if got, made, err := s.Commit(c); err != nil || made || got != id {
		t.Errorf("Commit = %s, %v, %v; want %s, false", got, made, err, id)
	}
}

func TestCommitReplacesTheWholeProject(t *testing.T) {
	t.Parallel()
	s := newStore(t, testkit.NewRemote(t))
	save(t, s, "other", map[string]string{"b": "other"})
	save(t, s, key, map[string]string{"a": "1", "gone": "2", "x": "file"})
	c := change(t, s, key, map[string]string{"a": "1", "x/y": "now a folder"})
	f := c.Files["a"]
	f.Exec = true
	c.Files["a"] = f
	if _, made, err := s.Commit(c); err != nil || !made {
		t.Fatal(made, err)
	}
	wantFiles(t, s.Dir(), key, map[string]string{"a": "1", "x/y": "now a folder"})
	if _, files, err := s.Load(head(t, s), key); err != nil || !files["a"].Exec || files["x/y"].Exec {
		t.Errorf("Load = %+v, %v", files, err)
	}

	c.Remove, c.Parent = true, head(t, s)
	if _, made, err := s.Commit(c); err != nil || !made {
		t.Fatal(made, err)
	}
	if keys, err := s.Keys(head(t, s)); err != nil || len(keys) != 1 || keys[0] != "other" {
		t.Errorf("Keys after Remove = %q, %v", keys, err)
	}
	c.Parent = head(t, s)
	if _, made, err := s.Commit(c); err != nil || made {
		t.Errorf("removing again: made=%v, %v", made, err)
	}
	wantFiles(t, s.Dir(), "other", map[string]string{"b": "other"})
}

func TestCommitRefusesMovedBranch(t *testing.T) {
	t.Parallel()
	s := newStore(t, testkit.NewRemote(t))
	save(t, s, key, map[string]string{"a": "1"})
	c := change(t, s, key, map[string]string{"a": "2"})
	var moved history.CommitID
	s.SetBeforeMove(func() {
		s.SetBeforeMove(nil)
		moved = save(t, s, "other", map[string]string{"b": "1"})
	})
	if id, made, err := s.Commit(c); err == nil || made {
		t.Errorf("Commit = %s, %v, %v; want an error", id, made, err)
	}
	if got := head(t, s); got != moved {
		t.Errorf("branch = %s, want %s untouched", got, moved)
	}
	wantFiles(t, s.Dir(), key, map[string]string{"a": "1"})
}

func TestCommitReportsFailedBranchMove(t *testing.T) {
	t.Parallel()
	s := newStore(t, testkit.NewRemote(t))
	id := save(t, s, key, map[string]string{"a": "1"})
	c := change(t, s, key, map[string]string{"a": "2"})
	if err := os.WriteFile(filepath.Join(s.Dir(), ".git/refs/heads/main.lock"), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if _, made, err := s.Commit(c); err == nil || made {
		t.Errorf("made = %v, err = %v; want a failure", made, err)
	}
	if head(t, s) != id {
		t.Error("the branch moved")
	}
}

func TestCommitLeavesNoTemporaryIndex(t *testing.T) {
	t.Parallel()
	s := newStore(t, testkit.NewRemote(t))
	save(t, s, key, map[string]string{"a": "1"})
	entries, err := os.ReadDir(filepath.Join(s.Dir(), ".git"))
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range entries {
		if strings.Contains(e.Name(), "aimd-index") {
			t.Errorf("left behind: %s", e.Name())
		}
	}
}

func TestCommitRefusesWhatGitCannotStore(t *testing.T) {
	t.Parallel()
	s := newStore(t, testkit.NewRemote(t))
	for _, p := range []string{"../../x", ".git/config", "a//b"} {
		if _, made, err := s.Commit(change(t, s, key, map[string]string{p: "x"})); err == nil || made {
			t.Errorf("Commit accepted the path %q", p)
		}
	}
	for _, k := range []string{"", "..", "a/b", ".git"} {
		if _, made, err := s.Commit(change(t, s, k, map[string]string{"a": "x"})); err == nil || made {
			t.Errorf("Commit accepted the key %q", k)
		}
	}
	missing := history.Change{Parent: head(t, s), Key: key, Files: history.Tree{"a": {Blob: history.BlobID(strings.Repeat("1", 40))}}}
	if _, made, err := s.Commit(missing); err == nil || made {
		t.Error("Commit accepted a blob the store does not have")
	}
	if head(t, s) != "" {
		t.Error("something was committed")
	}
}

func TestRefreshCopiesRepairsAndRemoves(t *testing.T) {
	t.Parallel()
	s := newStore(t, testkit.NewRemote(t))
	if err := s.RefreshCopies(); err != nil {
		t.Fatalf("RefreshCopies on an empty store: %v", err)
	}
	save(t, s, key, map[string]string{"a": "1", "b": "2"})
	if err := s.RefreshCopies(); err != nil {
		t.Fatal(err)
	}
	a := filepath.Join(s.Dir(), "projects", key, "files", "a")
	if err := os.WriteFile(a, []byte("edited in the store"), 0o600); err != nil {
		t.Fatal(err)
	}
	save(t, s, key, map[string]string{"a": "1"})
	if err := s.RefreshCopies(); err != nil {
		t.Fatal(err)
	}
	if b, err := os.ReadFile(a); err != nil || string(b) != "1" {
		t.Errorf("a = %q, %v", b, err)
	}
	if _, err := os.Stat(filepath.Join(filepath.Dir(a), "b")); err == nil {
		t.Error("b still has a readable copy")
	}
}

// A save describes the whole project as it was read together with one commit. On top
// of another one, it would undo what that one saved.
func TestCommitOnlyOnTheExpectedSave(t *testing.T) {
	t.Parallel()
	s := newStore(t, testkit.NewRemote(t))
	save(t, s, key, map[string]string{"a": "1"})
	mine := change(t, s, key, map[string]string{"a": "2"})
	other := save(t, s, key, map[string]string{"a": "1", "b": "1"})
	if _, made, err := s.Commit(mine); !errors.Is(err, history.ErrStoreChanged) || made {
		t.Errorf("Commit: made = %v, err = %v", made, err)
	}
	if head(t, s) != other {
		t.Error("the branch moved")
	}
}

// The readable copies say nothing about what is saved: they may be old, or edited.
func TestCommitIgnoresTheReadableCopies(t *testing.T) {
	t.Parallel()
	s := newStore(t, testkit.NewRemote(t))
	save(t, s, key, map[string]string{"a": "1"})
	if err := s.RefreshCopies(); err != nil {
		t.Fatal(err)
	}
	c := change(t, s, key, map[string]string{"a": "2"})
	if err := os.WriteFile(filepath.Join(s.Dir(), "projects", key, "files/a"), []byte("2"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, made, err := s.Commit(c); err != nil || !made {
		t.Errorf("Commit: made = %v, %v", made, err)
	}
	wantFiles(t, s.Dir(), key, map[string]string{"a": "2"})
}
