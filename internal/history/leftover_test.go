package history_test

import (
	"bufio"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/CyberSecAuto-Labs/aimd/internal/history"
	"github.com/CyberSecAuto-Labs/aimd/internal/testkit"
)

// lockFile makes a file as git leaves it when it is killed.
func lockFile(t *testing.T, s *history.Store, name string, age time.Duration) string {
	t.Helper()
	p := filepath.Join(s.Dir(), ".git", name)
	if err := os.MkdirAll(filepath.Dir(p), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	then := time.Now().Add(-age)
	if err := os.Chtimes(p, then, then); err != nil {
		t.Fatal(err)
	}
	return p
}

func exists(p string) bool {
	_, err := os.Lstat(p)
	return err == nil
}

func TestClearLeftovers(t *testing.T) {
	t.Parallel()
	s := newStore(t, testkit.NewRemote(t))
	save(t, s, key, map[string]string{"a": "1"})
	push(t, s, history.Pushed)
	for _, name := range []string{"index.lock", "HEAD.lock", "packed-refs.lock", "refs/heads/main.lock", "refs/aimd/remote/main.lock"} {
		p := lockFile(t, s, name, time.Minute)
		if err := s.ClearLeftovers(); err != nil {
			t.Fatal(err)
		}
		if exists(p) {
			t.Errorf("%s is still there", name)
		}
	}
	// aimd's own locks are held by processes, not by being there.
	for _, name := range []string{"aimd.lock", "aimd-watch.lock", "refs/heads/main"} {
		p := filepath.Join(s.Dir(), ".git", name)
		if !exists(p) {
			lockFile(t, s, name, time.Hour)
		}
		if err := s.ClearLeftovers(); err != nil {
			t.Fatal(err)
		}
		if !exists(p) {
			t.Errorf("%s is gone", name)
		}
	}
	save(t, s, key, map[string]string{"a": "2"})
	push(t, s, history.Pushed)
}

// A git that still runs finishes first. One that was killed a moment ago does not
// keep the next save from being pushed.
func TestClearLeftoversWaits(t *testing.T) {
	t.Parallel()
	s := newStore(t, testkit.NewRemote(t))
	held := lockFile(t, s, "refs/heads/main.lock", 0)
	var removed time.Time
	done := make(chan error, 1)
	go func() {
		time.Sleep(300 * time.Millisecond)
		removed = time.Now()
		done <- os.Remove(held)
	}()
	if err := s.ClearLeftovers(); err != nil {
		t.Fatal(err)
	}
	back := time.Now()
	if err := <-done; err != nil {
		t.Errorf("the lock of a running git was taken away: %v", err)
	}
	if back.Before(removed) || back.Sub(removed) > 5*time.Second {
		t.Errorf("returned %s after the lock was gone", back.Sub(removed))
	}

	for _, age := range []time.Duration{9 * time.Second, -time.Hour} { // the clock may have been set back
		p := lockFile(t, s, "index.lock", age)
		if err := s.ClearLeftovers(); err != nil || exists(p) {
			t.Errorf("made %s ago: still there, %v", age, err)
		}
	}
}

func TestClearLeftoversOfAReftable(t *testing.T) {
	t.Setenv("GIT_DEFAULT_REF_FORMAT", "reftable")
	s := newStore(t, testkit.NewRemote(t))
	save(t, s, key, map[string]string{"a": "1"})
	if !exists(filepath.Join(s.Dir(), ".git", "reftable", "tables.list")) {
		t.Skip("this git has no reftable")
	}
	lockFile(t, s, "reftable/tables.list.lock", time.Minute)
	if err := s.ClearLeftovers(); err != nil {
		t.Fatal(err)
	}
	save(t, s, key, map[string]string{"a": "2"})
}

// A git that outlived its aimd may hold a lock for longer, for example while the
// computer sleeps.
func TestClearLeftoversSparesALivingGit(t *testing.T) {
	t.Parallel()
	s := newStore(t, testkit.NewRemote(t))
	if err := s.ClearLeftovers(); err != nil {
		t.Fatal(err)
	}
	first := save(t, s, key, map[string]string{"a": "1"})
	second := save(t, s, key, map[string]string{"a": "2"})
	in, out, done := s.StartGit("update-ref", "--stdin")
	if _, err := fmt.Fprintf(in, "start\nupdate refs/heads/main %s %s\nprepare\n", first, second); err != nil {
		t.Fatal(err)
	}
	answers := bufio.NewReader(out)
	for _, want := range []string{"start: ok\n", "prepare: ok\n"} {
		if line, err := answers.ReadString('\n'); err != nil || line != want {
			t.Fatalf("git said %q, %v", line, err)
		}
	}
	lock := filepath.Join(s.Dir(), ".git", "refs/heads/main.lock")
	then := time.Now().Add(-time.Hour)
	if err := os.Chtimes(lock, then, then); err != nil {
		t.Fatal(err)
	}
	cleared := make(chan error, 1)
	go func() { cleared <- s.ClearLeftovers() }()
	select {
	case err := <-cleared:
		t.Errorf("it did not wait: %v", err)
	case <-time.After(500 * time.Millisecond):
	}
	if _, err := fmt.Fprintln(in, "commit"); err != nil {
		t.Error(err)
	}
	if err := errors.Join(in.Close(), done()); err != nil {
		t.Errorf("git: %v", err)
	}
	if err := <-cleared; err != nil {
		t.Error(err)
	}
	if got := head(t, s); got != first {
		t.Errorf("main is at %s, want %s", got, first)
	}
}
