package history_test

import (
	"errors"
	"slices"
	"testing"
	"time"

	"github.com/CyberSecAuto-Labs/aimd/internal/history"
	"github.com/CyberSecAuto-Labs/aimd/internal/testkit"
)

func versions(t *testing.T, s *history.Store, path string, limit int) []history.Version {
	t.Helper()
	v, err := s.Log(key, path, limit)
	if err != nil {
		t.Fatalf("Log(%q): %v", path, err)
	}
	return v
}

func TestLog(t *testing.T) {
	t.Parallel()
	s := newStore(t, testkit.NewRemote(t))
	if v := versions(t, s, "", 0); len(v) != 0 {
		t.Errorf("Log of an empty store = %+v", v)
	}
	added := save(t, s, key, map[string]string{"notes/a": "1", "b": "1"})
	save(t, s, "other", map[string]string{"notes/a": "x"})
	changed := save(t, s, key, map[string]string{"notes/a": "2", "b": "1"})
	deleted := save(t, s, key, map[string]string{"b": "1"})

	v := versions(t, s, "notes/a", 0)
	want := []struct {
		id   history.CommitID
		kind history.ChangeKind
	}{{deleted, history.Deleted}, {changed, history.Changed}, {added, history.Added}}
	if len(v) != len(want) {
		t.Fatalf("Log = %+v", v)
	}
	for i, w := range want {
		if v[i].ID != w.id || len(v[i].Changes) != 1 || v[i].Changes[0] != (history.PathChange{Path: "notes/a", Kind: w.kind}) {
			t.Errorf("version %d = %+v, want %s %v", i, v[i], w.id, w.kind)
		}
		if v[i].Verb != "save" || v[i].Machine != "laptop" || time.Since(v[i].When) > time.Hour {
			t.Errorf("version %d = %+v", i, v[i])
		}
	}
	if v := versions(t, s, "notes", 0); len(v) != 3 {
		t.Errorf("Log of the folder = %+v", v)
	}
	if v := versions(t, s, "", 2); len(v) != 2 || v[0].ID != deleted {
		t.Errorf("Log with a limit = %+v", v)
	}
	if v := versions(t, s, "nope", 0); len(v) != 0 {
		t.Errorf("Log of an unknown path = %+v", v)
	}
}

func TestLogShowsBothHistories(t *testing.T) {
	t.Parallel()
	_, s, theirs := twoMachines(t)
	mine := save(t, s, key, map[string]string{"a": "mine"})
	push(t, s, history.UnknownSaves)
	if _, err := s.KeepMine("laptop"); err != nil {
		t.Fatal(err)
	}
	var ids []history.CommitID
	for _, v := range versions(t, s, "a", 0) {
		ids = append(ids, v.ID)
	}
	if len(ids) != 3 || !slices.Contains(ids, theirs) || !slices.Contains(ids, mine) {
		t.Errorf("versions = %q, want %s and %s among three", ids, theirs, mine)
	}
	if got, err := s.Resolve(string(theirs)); err != nil || got != theirs {
		t.Errorf("Resolve = %s, %v", got, err)
	}
}

func TestLogDifficultNames(t *testing.T) {
	t.Parallel()
	s := newStore(t, testkit.NewRemote(t))
	names := []string{"plan", "plan ", "é\"q'.md", "tab\there", "line\nbreak", "*", ":(top)x", "-n"}
	for _, n := range names {
		_, files, err := s.Load(head(t, s), key)
		if err != nil && !errors.Is(err, history.ErrNothingSaved) {
			t.Fatal(err)
		}
		c := change(t, s, key, map[string]string{n: "x"})
		for p, f := range files {
			c.Files[p] = f
		}
		if _, _, err := s.Commit(c); err != nil {
			t.Fatalf("%q: %v", n, err)
		}
	}
	for _, n := range names {
		v := versions(t, s, n, 0)
		if len(v) != 1 || len(v[0].Changes) != 1 || v[0].Changes[0].Path != n {
			t.Errorf("Log(%q) = %+v", n, v)
		}
	}
}

func TestProof(t *testing.T) {
	t.Parallel()
	s := newStore(t, testkit.NewRemote(t))
	first := save(t, s, key, map[string]string{"a": "1"})
	p, err := s.Prove(key, "a", first)
	if err != nil {
		t.Fatal(err)
	}
	save(t, s, key, map[string]string{"a": "2"})
	if err := s.Verify(p); err != nil {
		t.Errorf("Verify of an older save: %v", err)
	}
	if !p.Covers(key, "a", []byte("1"), false) {
		t.Error("the proof does not cover what was saved")
	}
	for name, covers := range map[string]bool{
		"other key":     p.Covers("other", "a", []byte("1"), false),
		"other path":    p.Covers(key, "b", []byte("1"), false),
		"other content": p.Covers(key, "a", []byte("2"), false),
		"other mode":    p.Covers(key, "a", []byte("1"), true),
		"empty proof":   history.Proof{}.Covers("", "", nil, false),
	} {
		if covers {
			t.Errorf("%s: covered", name)
		}
	}
	if s.Verify(history.Proof{}) == nil {
		t.Error("Verify accepted an empty proof")
	}
	if _, err := s.Prove(key, "b", first); err == nil {
		t.Error("Prove succeeded for a file that was not saved")
	}
}

func TestVerifyRejectsUnreachableCommit(t *testing.T) {
	t.Parallel()
	s := newStore(t, testkit.NewRemote(t))
	first := save(t, s, key, map[string]string{"a": "1"})
	second := save(t, s, key, map[string]string{"a": "2"})
	p, err := s.Prove(key, "a", second)
	if err != nil {
		t.Fatal(err)
	}
	testkit.Git(t, s.Dir(), "update-ref", "refs/heads/main", string(first))
	if err := s.Verify(p); err == nil {
		t.Error("Verify accepted a commit that is no longer on the branch")
	}
}

func TestLastSave(t *testing.T) {
	t.Parallel()
	s := newStore(t, testkit.NewRemote(t))
	want := func(id history.CommitID, newest bool) {
		t.Helper()
		if got, is, err := s.LastSave(key, "backup"); err != nil || got != id || is != newest {
			t.Errorf("LastSave = %s, %v, %v; want %s, %v", got, is, err, id, newest)
		}
	}
	want("", false)
	save(t, s, "other", map[string]string{"a": "1"})
	want("", false)
	first := save(t, s, key, map[string]string{"a": "1"})
	save(t, s, "other", map[string]string{"a": "2"})
	want(first, true)
	c := change(t, s, key, map[string]string{"a": "2"})
	c.Verb = "backup"
	if _, _, err := s.Commit(c); err != nil {
		t.Fatal(err)
	}
	want(first, false)
	// The same files again, but this time as a save.
	c = change(t, s, key, map[string]string{"a": "2"})
	c.Again = true
	again, made, err := s.Commit(c)
	if err != nil || !made {
		t.Fatalf("Commit: made = %v, %v", made, err)
	}
	want(again, true)
}
