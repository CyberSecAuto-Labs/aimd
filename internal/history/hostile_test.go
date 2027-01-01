package history_test

import (
	"errors"
	"maps"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/CyberSecAuto-Labs/aimd/internal/history"
	"github.com/CyberSecAuto-Labs/aimd/internal/testkit"
)

// These tests put unusual settings and content in the store's repository. None of
// them may redirect aimd, change saved bytes, or make a wrong save look right.

func TestWorktreeSettingIsIgnored(t *testing.T) {
	t.Parallel()
	remote := testkit.NewRemote(t)
	s := newStore(t, remote)
	project := t.TempDir()
	victim := filepath.Join(project, "projects", key, "files", "a")
	if err := os.MkdirAll(filepath.Dir(victim), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(victim, []byte("theirs"), 0o600); err != nil {
		t.Fatal(err)
	}
	testkit.Git(t, s.Dir(), "config", "core.worktree", project)
	s, err := history.Open(s.Dir(), remote)
	if err != nil {
		t.Fatal(err)
	}
	save(t, s, key, map[string]string{"a": "private"})
	if err := s.RefreshCopies(); err != nil {
		t.Fatal(err)
	}
	if b, err := os.ReadFile(victim); err != nil || string(b) != "theirs" {
		t.Errorf("a file outside the store = %q, %v", b, err)
	}
}

func TestStoreAddressRewriteIsRefused(t *testing.T) {
	t.Parallel()
	for _, setting := range []string{"insteadOf", "pushInsteadOf"} {
		remote, second := testkit.NewRemote(t), testkit.NewRemote(t)
		s := newStore(t, remote)
		save(t, s, key, map[string]string{"a": "1"})
		testkit.Git(t, s.Dir(), "config", "url."+second+"."+setting, remote)
		if state, err := s.Push(head(t, s)); err == nil || state != history.NotPushed {
			t.Errorf("%s: Push = %v", setting, state)
		}
		if err := s.Wipe("laptop"); err == nil {
			t.Errorf("%s: Wipe succeeded", setting)
		}
		if _, err := history.Open(s.Dir(), remote); err == nil {
			t.Errorf("%s: Open succeeded", setting)
		}
		if refs := testkit.Git(t, second, "for-each-ref"); refs != "" {
			t.Errorf("%s: the other repository received:\n%s", setting, refs)
		}
	}
}

// Git has a second file of settings for one folder, which --local does not list.
func TestAddressRewriteInWorktreeSettings(t *testing.T) {
	t.Parallel()
	remote, second := testkit.NewRemote(t), testkit.NewRemote(t)
	s := newStore(t, remote)
	save(t, s, key, map[string]string{"a": "1"})
	testkit.Git(t, s.Dir(), "config", "extensions.worktreeConfig", "true")
	testkit.Git(t, s.Dir(), "config", "--worktree", "url."+second+".pushInsteadOf", remote)
	if state, err := s.Push(head(t, s)); err == nil {
		t.Errorf("Push = %v", state)
	}
	if refs := testkit.Git(t, second, "for-each-ref"); refs != "" {
		t.Errorf("the other repository received:\n%s", refs)
	}
}

func TestReplacedObjectsAreIgnored(t *testing.T) {
	t.Parallel()
	s := newStore(t, testkit.NewRemote(t))
	first := save(t, s, key, map[string]string{"a": "one"})
	second := save(t, s, key, map[string]string{"a": "two"})
	testkit.Git(t, s.Dir(), "replace", string(second), string(first))
	if p, err := s.Prove(key, "a", second); err != nil || p.Covers(key, "a", []byte("one"), false) {
		t.Errorf("the proof covers the replacement (%v)", err)
	}
	save(t, s, key, map[string]string{"a": "one"})
	testkit.Git(t, s.Dir(), "replace", "-d", string(second))
	wantFiles(t, s.Dir(), key, map[string]string{"a": "one"})
}

// object returns the path of a loose object.
func object(s *history.Store, id string) string {
	return filepath.Join(s.Dir(), ".git", "objects", id[:2], id[2:])
}

func damage(t *testing.T, path string) {
	t.Helper()
	if err := os.Chmod(path, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte("damaged"), 0o600); err != nil {
		t.Fatal(err)
	}
}

func TestDamagedContentIsNotASave(t *testing.T) {
	t.Parallel()
	s := newStore(t, testkit.NewRemote(t))
	c := change(t, s, key, map[string]string{"a": "one"})
	damage(t, object(s, string(c.Files["a"].Blob)))
	if _, made, err := s.Commit(c); err == nil || made {
		t.Errorf("Commit: made = %v, err = %v", made, err)
	}

	c = change(t, s, key, map[string]string{"a": "two"})
	id, _, err := s.Commit(c)
	if err != nil {
		t.Fatal(err)
	}
	p, err := s.Prove(key, "a", id)
	if err != nil {
		t.Fatal(err)
	}
	damage(t, object(s, string(c.Files["a"].Blob)))
	if err := s.Verify(p); err == nil {
		t.Error("Verify accepted a save that cannot be read back")
	}
	if _, err := s.Prove(key, "a", id); err == nil {
		t.Error("Prove accepted a save that cannot be read back")
	}
}

func TestMissingContentIsWrittenAgain(t *testing.T) {
	t.Parallel()
	remote := testkit.NewRemote(t)
	s := newStore(t, remote)
	id := save(t, s, key, map[string]string{"a": "one"})
	s, err := history.Open(s.Dir(), remote)
	if err != nil {
		t.Fatal(err)
	}
	_, files, err := s.Load(id, key)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(object(s, string(files["a"].Blob))); err != nil {
		t.Fatal(err)
	}
	if _, files, err = s.Load(id, key); err != nil {
		t.Fatal(err)
	}
	if _, err := s.WriteBlob([]byte("one")); err != nil {
		t.Fatal(err)
	}
	if b, err := s.ReadBlob(files["a"].Blob); err != nil || string(b) != "one" {
		t.Errorf("ReadBlob = %q, %v", b, err)
	}
}

// remoteWith returns a remote whose main branch holds the given files, next to another
// project that aimd saved.
func remoteWith(t *testing.T, msg string, files map[string]string) string {
	t.Helper()
	remote := testkit.NewRemote(t)
	files = maps.Clone(files)
	files["projects/other/project.json"] = `{"format":1,"name":"other","tracked":[]}`
	var index strings.Builder
	for p, content := range files {
		blob := strings.TrimSpace(testkit.GitIn(t, remote, []byte(content), "hash-object", "-w", "--stdin"))
		index.WriteString("100644 " + blob + " 0\t" + p + "\x00")
	}
	testkit.GitIn(t, remote, []byte(index.String()), "update-index", "-z", "--index-info")
	tree := strings.TrimSpace(testkit.Git(t, remote, "write-tree"))
	commit := strings.TrimSpace(testkit.GitIn(t, remote, []byte(msg), "commit-tree", tree))
	testkit.Git(t, remote, "update-ref", "refs/heads/main", commit)
	return remote
}

func TestProjectWithoutDescriptionIsNotEmpty(t *testing.T) {
	t.Parallel()
	s := newStore(t, remoteWith(t, "x", map[string]string{"projects/" + key + "/files/a": "1"}))
	if _, _, err := s.Load(head(t, s), key); err == nil || errors.Is(err, history.ErrNothingSaved) {
		t.Errorf("Load = %v; the project has files", err)
	}
	if _, made, err := s.Commit(change(t, s, key, map[string]string{"b": "1"})); err == nil || made {
		t.Errorf("Commit replaced files it does not know: %v, %v", made, err)
	}
}

func TestDecomposedNames(t *testing.T) {
	t.Parallel()
	s := newStore(t, testkit.NewRemote(t))
	name := "cafe\u0301.md"
	id := save(t, s, key, map[string]string{name: "x"})
	if _, err := s.Prove(key, name, id); err != nil {
		t.Error(err)
	}
	if v := versions(t, s, name, 0); len(v) != 1 || v[0].Changes[0].Path != name {
		t.Errorf("Log = %+v", v)
	}
}

func TestWipeKeepsAConcurrentSave(t *testing.T) {
	t.Parallel()
	remote := testkit.NewRemote(t)
	s := newStore(t, remote)
	first := save(t, s, key, map[string]string{"a": "1"})
	push(t, s, history.Pushed)
	second := save(t, s, key, map[string]string{"a": "2"})
	testkit.Git(t, s.Dir(), "update-ref", "refs/heads/main", string(first))
	hook := "#!/bin/sh\nunset $(git rev-parse --local-env-vars)\ngit --git-dir='" + s.Dir() + "/.git' update-ref refs/heads/main " + string(second) + "\n"
	if err := os.WriteFile(remote+"/hooks/post-receive", []byte(hook), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := s.Wipe("laptop"); err == nil {
		t.Error("Wipe reported success although the store changed meanwhile")
	}
	if head(t, s) != second {
		t.Error("the save made meanwhile is gone")
	}
}

func TestUnmergedFilesAreUnfinished(t *testing.T) {
	t.Parallel()
	s := newStore(t, testkit.NewRemote(t))
	save(t, s, key, map[string]string{"a": "1"})
	blob := strings.TrimSpace(testkit.GitIn(t, s.Dir(), []byte("x"), "hash-object", "-w", "--stdin"))
	testkit.GitIn(t, s.Dir(), []byte("100644 "+blob+" 2\tc\x00100644 "+blob+" 3\tc\x00"), "update-index", "-z", "--index-info")
	if err := s.Check(); !errors.Is(err, history.ErrUnfinishedGit) {
		t.Errorf("Check = %v, want ErrUnfinishedGit", err)
	}
}

func TestResolveIgnoresTags(t *testing.T) {
	t.Parallel()
	s := newStore(t, testkit.NewRemote(t))
	first := save(t, s, key, map[string]string{"a": "1"})
	second := save(t, s, key, map[string]string{"a": "2"})
	testkit.Git(t, s.Dir(), "tag", string(first[:8]), string(second))
	if got, err := s.Resolve(string(first[:8])); err != nil || got != first {
		t.Errorf("Resolve = %s, %v; want %s", got, err, first)
	}
}

func TestCopiesOfAConventionalCloneAreRaw(t *testing.T) {
	t.Parallel()
	remote := testkit.NewRemote(t)
	files := map[string]string{".gitattributes": "* text eol=crlf\n", "a": "1\n2\n"}
	s := newStore(t, remote)
	save(t, s, key, files)
	push(t, s, history.Pushed)
	clone := filepath.Join(t.TempDir(), "store")
	testkit.Git(t, t.TempDir(), "clone", "-q", "--no-checkout", remote, clone)
	s, err := history.Open(clone, remote)
	if err != nil {
		t.Fatal(err)
	}
	if err := s.RefreshCopies(); err != nil {
		t.Fatal(err)
	}
	if b, err := os.ReadFile(filepath.Join(clone, "projects", key, "files", "a")); err != nil || string(b) != files["a"] {
		t.Errorf("readable copy = %q, %v", b, err)
	}
}

func TestLogSurvivesOddMessages(t *testing.T) {
	t.Parallel()
	s := newStore(t, remoteWith(t, "x\n\nAimd-Verb: a\x1fb\nAimd-Machine: one\n two\n",
		map[string]string{"projects/" + key + "/project.json": `{"format":1}`, "projects/" + key + "/files/a": "1"}))
	mine := save(t, s, key, map[string]string{"a": "2"})
	v := versions(t, s, "a", 0)
	if len(v) != 2 || v[0].ID != mine || v[0].Verb != "save" {
		t.Errorf("Log = %+v", v)
	}
	if v := versions(t, s, "a", 1); len(v) != 1 || v[0].Machine != "laptop" {
		t.Errorf("Log with a limit = %+v", v)
	}
}

func TestInitTakesOverTheObjectFormat(t *testing.T) {
	t.Parallel()
	remote := filepath.Join(t.TempDir(), "r.git")
	testkit.Git(t, t.TempDir(), "init", "-q", "--bare", "-b", "main", "--object-format=sha256", remote)
	s := newStore(t, remote)
	id := save(t, s, key, map[string]string{"a": "1"})
	push(t, s, history.Pushed)
	if len(id) != 64 {
		t.Errorf("commit id %q is not SHA-256", id)
	}
	wantFiles(t, remote, key, map[string]string{"a": "1"})
	again := newStore(t, remote)
	save(t, again, key, map[string]string{"a": "2"})
	push(t, again, history.Pushed)
}

func TestCommitIdentity(t *testing.T) {
	t.Parallel()
	s := newStore(t, testkit.NewRemote(t))
	save(t, s, key, map[string]string{"a": "1"})
	const bot = "aimd-bot <aimd-bot@cybersecauto-labs.org>"
	if got := strings.TrimSpace(testkit.Git(t, s.Dir(), "log", "-1", "--format=%an <%ae>|%cn <%ce>", "main")); got != bot+"|"+bot {
		t.Errorf("identity = %s", got)
	}
}

// What did not change must be readable too, or the newest version is not saved.
func TestDamagedUnchangedContentIsNotASave(t *testing.T) {
	t.Parallel()
	for name, change := range map[string]string{"nothing changed": "1", "another file changed": "2"} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			s := newStore(t, testkit.NewRemote(t))
			files := map[string]string{"a": strings.Repeat("line1234", 1<<15), "b": "1"}
			id := save(t, s, key, files)
			path := object(s, string(s.BlobID([]byte(files["a"]))))
			fi, err := os.Stat(path)
			if err != nil {
				t.Fatal(err)
			}
			if err := errors.Join(os.Chmod(path, 0o600), os.Truncate(path, fi.Size()/2)); err != nil {
				t.Fatal(err)
			}
			if _, _, err := s.Load(id, key); err != nil {
				t.Fatal(err)
			}
			files["b"] = change
			if _, made, err := s.Commit(changeOf(t, s, files)); err == nil || made {
				t.Errorf("Commit = %v, %v", made, err)
			}
			if got := head(t, s); got != id {
				t.Errorf("main moved to %s", got)
			}
		})
	}
}

func changeOf(t *testing.T, s *history.Store, files map[string]string) history.Change {
	t.Helper()
	return change(t, s, key, files)
}
