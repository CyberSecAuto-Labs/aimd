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

// oldStore puts a commit of the symlink versions' format on repo's main branch.
func oldStore(t *testing.T, repo string) {
	t.Helper()
	blob := strings.TrimSpace(testkit.GitIn(t, repo, []byte(`{"version":1}`), "hash-object", "-w", "--stdin"))
	testkit.GitIn(t, repo, []byte("100644 "+blob+" 0\t.aimd/registry.json\x00"), "update-index", "-z", "--index-info")
	tree := strings.TrimSpace(testkit.Git(t, repo, "write-tree"))
	commit := strings.TrimSpace(testkit.Git(t, repo, "commit-tree", tree, "-m", "init"))
	testkit.Git(t, repo, "update-ref", "refs/heads/main", commit)
}

func TestInitAndReopen(t *testing.T) {
	t.Parallel()
	remote := testkit.NewRemote(t)
	s := newStore(t, remote)
	if id := head(t, s); id != "" {
		t.Errorf("Head of a new store = %q, want none", id)
	}
	if _, _, err := s.Load("", key); !errors.Is(err, history.ErrNothingSaved) {
		t.Errorf("Load from an empty store: %v, want ErrNothingSaved", err)
	}
	id := save(t, s, key, map[string]string{"AGENTS.md": "hi\n"})
	push(t, s, history.Pushed)

	// A second machine starts from what the remote holds.
	other := newStore(t, remote)
	if head(t, other) != id {
		t.Errorf("Head = %s, want %s", head(t, other), id)
	}
	info, files, err := other.Load(id, key)
	if err != nil {
		t.Fatal(err)
	}
	if info.Format != 1 || info.Key != key || info.Name != "app" || info.RemoteURL != "https://example.com/me/app.git" ||
		len(info.Tracked) != 1 || info.Tracked[0].Path != "AGENTS.md" {
		t.Errorf("info = %+v", info)
	}
	if b, err := other.ReadBlob(files["AGENTS.md"].Blob); err != nil || string(b) != "hi\n" {
		t.Errorf("ReadBlob = %q, %v", b, err)
	}
	if keys, err := other.Keys(id); err != nil || len(keys) != 1 || keys[0] != key {
		t.Errorf("Keys = %q, %v", keys, err)
	}
	reopened(t, other, remote)
}

func reopened(t *testing.T, other *history.Store, remote string) {
	t.Helper()
	copied := filepath.Join(other.Dir(), "projects", key, "files", "AGENTS.md")
	if b, err := os.ReadFile(copied); err != nil || string(b) != "hi\n" {
		t.Errorf("readable copy = %q, %v", b, err)
	}
	if _, err := history.Init(other.Dir(), remote); err != nil {
		t.Errorf("Init on the same store again: %v", err)
	}
	if fi, err := os.Stat(other.Dir()); err != nil || fi.Mode().Perm() != 0o700 {
		t.Errorf("store folder mode = %v, %v", fi.Mode().Perm(), err)
	}
}

func TestOpenRefusesOldStore(t *testing.T) {
	t.Parallel()
	t.Run("local commit", func(t *testing.T) {
		t.Parallel()
		remote := testkit.NewRemote(t)
		oldStore(t, remote)
		clone := filepath.Join(t.TempDir(), "store")
		testkit.Git(t, t.TempDir(), "clone", "-q", "--no-checkout", remote, clone)
		if _, err := history.Open(clone, remote); !errors.Is(err, history.ErrOldFormat) {
			t.Errorf("Open = %v, want ErrOldFormat", err)
		}
		fresh := filepath.Join(t.TempDir(), "store")
		if _, err := history.Init(fresh, remote); !errors.Is(err, history.ErrOldFormat) {
			t.Errorf("Init = %v, want ErrOldFormat", err)
		}
		if _, err := os.Lstat(fresh); !errors.Is(err, os.ErrNotExist) {
			t.Errorf("a refused Init left %s behind", fresh)
		}
	})
	t.Run("only the fetched commit", func(t *testing.T) {
		t.Parallel()
		remote := testkit.NewRemote(t)
		s := newStore(t, remote)
		save(t, s, key, map[string]string{"a": "1"})
		oldStore(t, remote)
		if _, err := s.Push(head(t, s)); !errors.Is(err, history.ErrOldFormat) {
			t.Errorf("Push = %v, want ErrOldFormat", err)
		}
		if _, err := history.Open(s.Dir(), remote); !errors.Is(err, history.ErrOldFormat) {
			t.Errorf("Open = %v, want ErrOldFormat", err)
		}
	})
}

func TestInitRefusesOtherAddress(t *testing.T) {
	t.Parallel()
	s := newStore(t, testkit.NewRemote(t))
	id := save(t, s, key, map[string]string{"a": "1"})
	before := testkit.Git(t, s.Dir(), "config", "--local", "--list")
	other := testkit.NewRemote(t)
	if _, err := history.Init(s.Dir(), other); !errors.Is(err, history.ErrOtherAddress) {
		t.Errorf("Init = %v, want ErrOtherAddress", err)
	}
	if _, err := history.Open(s.Dir(), other); !errors.Is(err, history.ErrOtherAddress) {
		t.Errorf("Open = %v, want ErrOtherAddress", err)
	}
	if after := testkit.Git(t, s.Dir(), "config", "--local", "--list"); after != before {
		t.Errorf("settings changed:\n%s\nwas:\n%s", after, before)
	}
	if head(t, s) != id {
		t.Error("Head changed")
	}
}

func TestInitUnreachableIsAnError(t *testing.T) {
	t.Parallel()
	parent := t.TempDir()
	missing := filepath.Join(t.TempDir(), "nowhere.git")
	_, err := history.Init(filepath.Join(parent, "store"), missing)
	if err == nil {
		t.Fatal("Init succeeded without a reachable remote")
	}
	if entries, _ := os.ReadDir(parent); len(entries) != 0 {
		t.Errorf("left behind: %v", entries)
	}
}

func TestInitErrorHidesCredentials(t *testing.T) {
	t.Parallel()
	// Git repeats the whole address when it does not know the protocol.
	_, err := history.Init(filepath.Join(t.TempDir(), "store"), "nosuch://user:s3cret@example.invalid/x.git")
	if err == nil || strings.Contains(err.Error(), "s3cret") {
		t.Errorf("err = %v", err)
	}
}

func TestInitRefusesOddPlaces(t *testing.T) {
	t.Parallel()
	remote := testkit.NewRemote(t)
	full := t.TempDir()
	if err := os.WriteFile(filepath.Join(full, "keep"), []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := history.Init(full, remote); err == nil {
		t.Error("Init accepted a folder with other files in it")
	}
	if _, err := os.Stat(filepath.Join(full, "keep")); err != nil {
		t.Error(err)
	}
	if _, err := history.Init(filepath.Join(t.TempDir(), "s"), "--upload-pack=touch x"); err == nil {
		t.Error("Init accepted an address that is an option")
	}
	testkit.Git(t, remote, "symbolic-ref", "HEAD", "refs/heads/master")
	c := strings.TrimSpace(testkit.Git(t, remote, "commit-tree", strings.TrimSpace(testkit.GitIn(t, remote, nil, "mktree")), "-m", "x"))
	testkit.Git(t, remote, "update-ref", "refs/heads/master", c)
	if _, err := history.Init(filepath.Join(t.TempDir(), "s"), remote); err == nil {
		t.Error("Init accepted a repository whose content is not on main")
	}
}

func TestOpenRefusesUnfinishedGit(t *testing.T) {
	t.Parallel()
	remote := testkit.NewRemote(t)
	s := newStore(t, remote)
	save(t, s, key, map[string]string{"a": "1"})

	merge := filepath.Join(s.Dir(), ".git", "MERGE_HEAD")
	if err := os.WriteFile(merge, []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := history.Open(s.Dir(), remote); !errors.Is(err, history.ErrUnfinishedGit) {
		t.Errorf("Open = %v, want ErrUnfinishedGit", err)
	}
	if err := s.Check(); !errors.Is(err, history.ErrUnfinishedGit) {
		t.Errorf("Check = %v, want ErrUnfinishedGit", err)
	}
	if err := os.Remove(merge); err != nil {
		t.Fatal(err)
	}
	testkit.Git(t, s.Dir(), "symbolic-ref", "HEAD", "refs/heads/other")
	if _, err := history.Open(s.Dir(), remote); !errors.Is(err, history.ErrNotOnMain) {
		t.Errorf("Open = %v, want ErrNotOnMain", err)
	}
	if _, err := history.Open(t.TempDir(), remote); !errors.Is(err, history.ErrNoStore) {
		t.Errorf("Open on an empty folder = %v, want ErrNoStore", err)
	}
}

func TestCheckPath(t *testing.T) {
	t.Parallel()
	// Whatever is accepted here, git must really store.
	s := newStore(t, testkit.NewRemote(t))
	files := map[string]string{}
	for _, ok := range []string{"a", "d/b", ".gitignore", ".gitmodules", "é", "a b ", "-x", "#", "a\nb", ".git-x/y", "git~", "git~2", "..a",
		"a:b", `a\b`, ".g it", "con", "x.", "\u200c"} {
		if err := history.CheckPath(ok); err != nil {
			t.Errorf("CheckPath(%q) = %v", ok, err)
		}
		files[ok] = "x"
	}
	save(t, s, key, files)
	wantFiles(t, s.Dir(), key, files)
	for _, bad := range []string{"", "/a", "a/", "a//b", ".", "..", "a/../b", ".git", "x/.GIT/y", "git~1", ".git ", ".git.", ".git:x", `.git\x`, `a\.git`,
		".g\u200cit", "\xff", "a\x00b"} {
		if err := history.CheckPath(bad); err == nil {
			t.Errorf("CheckPath(%q) accepted it", bad)
		}
	}
}

func TestLoadRefusesWhatItCannotTrust(t *testing.T) {
	t.Parallel()
	for name, project := range map[string]string{
		"newer format": `{"format":2,"tracked":[]}`,
		"no format":    `{}`,
		"not JSON":     `{`,
		"escaping":     `{"format":1,"tracked":[{"path":"../x"}]}`,
		"bad except":   `{"format":1,"tracked":[],"except":["/etc"]}`,
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			remote := testkit.NewRemote(t)
			blob := strings.TrimSpace(testkit.GitIn(t, remote, []byte(project), "hash-object", "-w", "--stdin"))
			testkit.GitIn(t, remote, []byte("100644 "+blob+" 0\tprojects/k/project.json\x00"), "update-index", "-z", "--index-info")
			tree := strings.TrimSpace(testkit.Git(t, remote, "write-tree"))
			testkit.Git(t, remote, "update-ref", "refs/heads/main", strings.TrimSpace(testkit.Git(t, remote, "commit-tree", tree, "-m", "x")))
			s := newStore(t, remote)
			if _, _, err := s.Load(head(t, s), "k"); err == nil {
				t.Error("Load accepted it")
			}
		})
	}
}

func TestResolve(t *testing.T) {
	t.Parallel()
	s := newStore(t, testkit.NewRemote(t))
	id := save(t, s, key, map[string]string{"a": "1"})
	if got, err := s.Resolve(string(id[:7])); err != nil || got != id {
		t.Errorf("Resolve = %q, %v", got, err)
	}
	for _, bad := range []string{"", "main", "HEAD~1", "0000000", "zz", "--all"} {
		if _, err := s.Resolve(bad); err == nil {
			t.Errorf("Resolve(%q) succeeded", bad)
		}
	}
	// A commit that is not part of the saved history is not a version.
	loose := strings.TrimSpace(testkit.Git(t, s.Dir(), "commit-tree", string(id)+"^{tree}", "-m", "loose"))
	if _, err := s.Resolve(loose[:10]); err == nil {
		t.Error("Resolve accepted a commit outside the branch")
	}
}
