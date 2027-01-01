package history_test

import (
	"errors"
	"os"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/CyberSecAuto-Labs/aimd/internal/history"
	"github.com/CyberSecAuto-Labs/aimd/internal/testkit"
)

func TestPushStates(t *testing.T) {
	t.Parallel()
	remote := testkit.NewRemote(t)
	s := newStore(t, remote)
	push(t, s, history.NothingToPush)
	id := save(t, s, key, map[string]string{"a": "1"})
	if n, unknown, err := s.Pending(); err != nil || n != 1 || unknown {
		t.Errorf("Pending = %d, %v, %v", n, unknown, err)
	}
	push(t, s, history.Pushed)
	if got := strings.TrimSpace(testkit.Git(t, remote, "rev-parse", "main")); got != string(id) {
		t.Errorf("remote = %s, want %s", got, id)
	}
	push(t, s, history.NothingToPush)
	if n, unknown, err := s.Pending(); err != nil || n != 0 || unknown {
		t.Errorf("Pending = %d, %v, %v", n, unknown, err)
	}

	away := remote + ".away"
	if err := os.Rename(remote, away); err != nil {
		t.Fatal(err)
	}
	save(t, s, key, map[string]string{"a": "2"})
	push(t, s, history.Offline)
	if s.PushProblem() == "" {
		t.Error("no reason given for the failed push")
	}
	if err := s.Reachable(); err == nil {
		t.Error("Reachable without a remote")
	}
	if err := os.Rename(away, remote); err != nil {
		t.Fatal(err)
	}
	push(t, s, history.Pushed)
	if err := s.Reachable(); err != nil {
		t.Error(err)
	}
	wantFiles(t, remote, key, map[string]string{"a": "2"})
}

func TestPushRejected(t *testing.T) {
	t.Parallel()
	remote := testkit.NewRemote(t)
	if err := os.WriteFile(remote+"/hooks/pre-receive", []byte("#!/bin/sh\necho no way; exit 1\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	s := newStore(t, remote)
	save(t, s, key, map[string]string{"a": "1"})
	push(t, s, history.Rejected)
	if !strings.Contains(s.PushProblem(), "no way") {
		t.Errorf("PushProblem = %q, want what the remote said", s.PushProblem())
	}
}

func TestPushIgnoresOtherAddresses(t *testing.T) {
	t.Parallel()
	remote, second := testkit.NewRemote(t), testkit.NewRemote(t)
	s := newStore(t, remote)
	testkit.Git(t, s.Dir(), "config", "remote.origin.pushurl", second)
	testkit.Git(t, s.Dir(), "config", "remote.pushDefault", second)
	save(t, s, key, map[string]string{"a": "1"})
	push(t, s, history.Pushed)
	wantFiles(t, remote, key, map[string]string{"a": "1"})
	if refs := testkit.Git(t, second, "for-each-ref"); refs != "" {
		t.Errorf("the other repository received:\n%s", refs)
	}
}

// twoMachines returns two stores of one remote whose histories have split: ours
// has "mine", the remote has "theirs", both after a common first save.
func twoMachines(t *testing.T) (remote string, s *history.Store, theirs history.CommitID) {
	t.Helper()
	remote = testkit.NewRemote(t)
	s = newStore(t, remote)
	save(t, s, "same", map[string]string{"x": "same"})
	save(t, s, key, map[string]string{"a": "first"})
	push(t, s, history.Pushed)
	other := newStore(t, remote)
	theirs = save(t, other, key, map[string]string{"a": "theirs"})
	push(t, other, history.Pushed)
	return remote, s, theirs
}

func TestPushStopsOnUnknownSaves(t *testing.T) {
	t.Parallel()
	remote, s, theirs := twoMachines(t)
	push(t, s, history.UnknownSaves) // even without anything new here
	save(t, s, key, map[string]string{"a": "mine"})
	push(t, s, history.UnknownSaves)
	if _, unknown, err := s.Pending(); err != nil || !unknown {
		t.Errorf("Pending: unknown = %v, %v", unknown, err)
	}
	if got := strings.TrimSpace(testkit.Git(t, remote, "rev-parse", "main")); got != string(theirs) {
		t.Error("the remote changed")
	}
	if keys, err := s.Differing(); err != nil || !slices.Equal(keys, []string{key}) {
		t.Errorf("Differing = %q, %v", keys, err)
	}
	save(t, s, key, map[string]string{"a": "mine again"})
	wantFiles(t, s.Dir(), key, map[string]string{"a": "mine again"})
}

func TestKeepMineWithoutFileChanges(t *testing.T) {
	t.Parallel()
	remote, s, theirs := twoMachines(t)
	mine := head(t, s)
	push(t, s, history.UnknownSaves)
	id, err := s.KeepMine("laptop")
	if err != nil {
		t.Fatal(err)
	}
	if got := strings.Fields(testkit.Git(t, s.Dir(), "rev-parse", string(id)+"^@")); !slices.Equal(got, []string{string(mine), string(theirs)}) {
		t.Errorf("parents = %q, want %s and %s", got, mine, theirs)
	}
	if a, b := testkit.Git(t, s.Dir(), "rev-parse", string(mine)+"^{tree}"), testkit.Git(t, s.Dir(), "rev-parse", string(id)+"^{tree}"); a != b {
		t.Error("the store content changed")
	}
	push(t, s, history.Pushed)
	wantFiles(t, remote, key, map[string]string{"a": "first"})
	if _, err := s.KeepMine("laptop"); err == nil {
		t.Error("KeepMine with nothing to combine succeeded")
	}
}

func TestKeepMineReportsFailedBranchMove(t *testing.T) {
	t.Parallel()
	_, s, _ := twoMachines(t)
	push(t, s, history.UnknownSaves)
	if err := os.WriteFile(s.Dir()+"/.git/refs/heads/main.lock", nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if id, err := s.KeepMine("laptop"); err == nil {
		t.Errorf("KeepMine = %s without moving the branch", id)
	}
}

func TestWipe(t *testing.T) {
	t.Parallel()
	remote := testkit.NewRemote(t)
	s := newStore(t, remote)
	save(t, s, key, map[string]string{"a": "1"})
	save(t, s, key, map[string]string{"a": "2"})
	push(t, s, history.Pushed)
	if err := s.Wipe("laptop"); err != nil {
		t.Fatal(err)
	}
	if n := strings.TrimSpace(testkit.Git(t, remote, "rev-list", "--count", "main")); n != "1" {
		t.Errorf("remote has %s commits, want 1", n)
	}
	if all := testkit.Git(t, remote, "ls-tree", "-r", "main"); all != "" {
		t.Errorf("the remote still holds:\n%s", all)
	}
	if head(t, s) != history.CommitID(strings.TrimSpace(testkit.Git(t, remote, "rev-parse", "main"))) {
		t.Error("the local store does not match the remote")
	}
	again := newStore(t, remote)
	save(t, again, key, map[string]string{"a": "3"})
	push(t, again, history.Pushed)
	wantFiles(t, remote, key, map[string]string{"a": "3"})
}

func TestWipeOfflineChangesNothing(t *testing.T) {
	t.Parallel()
	remote := testkit.NewRemote(t)
	s := newStore(t, remote)
	id := save(t, s, key, map[string]string{"a": "1"})
	if err := os.Rename(remote, remote+".away"); err != nil {
		t.Fatal(err)
	}
	if err := s.Wipe("laptop"); err == nil {
		t.Error("Wipe reported success without reaching the remote")
	}
	if head(t, s) != id {
		t.Error("the local store changed")
	}
}

func TestPushOnlyTheExpectedSave(t *testing.T) {
	t.Parallel()
	remote := testkit.NewRemote(t)
	s := newStore(t, remote)
	mine := save(t, s, key, map[string]string{"a": "1"})
	save(t, s, key, map[string]string{"a": "2"})
	if state, err := s.Push(mine); !errors.Is(err, history.ErrStoreChanged) || state != history.NotPushed {
		t.Errorf("Push = %v, %v", state, err)
	}
	if refs := testkit.Git(t, remote, "for-each-ref"); refs != "" {
		t.Errorf("the remote received:\n%s", refs)
	}
}

// Two saves wait. The time of the first says for how long.
func TestPendingSince(t *testing.T) {
	remote := testkit.NewRemote(t)
	s := newStore(t, remote)
	since := func() time.Time {
		t.Helper()
		when, err := s.PendingSince()
		if err != nil {
			t.Fatal(err)
		}
		return when
	}
	if got := since(); !got.IsZero() {
		t.Errorf("without any save: %v", got)
	}
	at := func(hour int, content string) time.Time {
		t.Helper()
		when := time.Date(2026, 5, 1, hour, 0, 0, 0, time.UTC)
		t.Setenv("GIT_COMMITTER_DATE", when.Format(time.RFC3339))
		save(t, s, key, map[string]string{"a": content})
		return when
	}
	first := at(7, "0")
	if got := since(); !got.Equal(first) {
		t.Errorf("before the first push: %v, want %v", got, first)
	}
	push(t, s, history.Pushed)
	if got := since(); !got.IsZero() {
		t.Errorf("all is pushed, but: %v", got)
	}
	want := at(8, "1")
	at(10, "2")
	if got := since(); !got.Equal(want) {
		t.Errorf("waiting since %v, want %v", got, want)
	}
}
