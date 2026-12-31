package projfs_test

import (
	"fmt"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/CyberSecAuto-Labs/aimd/internal/history"
	"github.com/CyberSecAuto-Labs/aimd/internal/projfs"
	"github.com/CyberSecAuto-Labs/aimd/internal/testkit"
)

func TestMain(m *testing.M) { testkit.Main(m) }

const key = "example.com~me~app"

var replacedAt = time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)

// fixture is a project folder with a store to prove saves with.
type fixture struct {
	t     *testing.T
	root  string
	dir   *projfs.Dir
	store *history.Store
}

func setup(t *testing.T) *fixture {
	t.Helper()
	f := &fixture{t: t, root: t.TempDir()}
	store, err := history.Init(filepath.Join(t.TempDir(), "store"), testkit.NewRemote(t))
	if err != nil {
		t.Fatal(err)
	}
	f.store = store
	gitDir := filepath.Join(f.root, ".git")
	if err := os.Mkdir(gitDir, 0o700); err != nil {
		t.Fatal(err)
	}
	f.dir = open(t, f.root, gitDir)
	f.dir.Now = func() time.Time { return replacedAt }
	return f
}

func open(t *testing.T, root, gitDir string) *projfs.Dir {
	t.Helper()
	d, err := projfs.Open(root, gitDir)
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	t.Cleanup(func() { _ = d.Close() })
	return d
}

func (f *fixture) write(rel, content string, mode os.FileMode) {
	f.t.Helper()
	p := filepath.Join(f.root, rel)
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		f.t.Fatal(err)
	}
	if err := os.WriteFile(p, []byte(content), mode); err != nil {
		f.t.Fatal(err)
	}
	if err := os.Chmod(p, mode); err != nil {
		f.t.Fatal(err)
	}
}

func (f *fixture) read(rel string) string {
	f.t.Helper()
	b, err := os.ReadFile(filepath.Join(f.root, rel))
	if err != nil {
		f.t.Fatal(err)
	}
	return string(b)
}

func (f *fixture) mode(rel string) os.FileMode {
	f.t.Helper()
	fi, err := os.Lstat(filepath.Join(f.root, rel))
	if err != nil {
		f.t.Fatal(err)
	}
	return fi.Mode()
}

// prove saves content for rel and returns the proof.
func (f *fixture) prove(rel, content string) history.Proof {
	f.t.Helper()
	id, err := f.store.WriteBlob([]byte(content))
	if err != nil {
		f.t.Fatal(err)
	}
	last, err := f.store.Head()
	if err != nil {
		f.t.Fatal(err)
	}
	at, _, err := f.store.Commit(history.Change{Parent: last, Key: key, Files: history.Tree{rel: {Blob: id}}, Verb: "save", Machine: "m"})
	if err != nil {
		f.t.Fatal(err)
	}
	p, err := f.store.Prove(key, rel, at)
	if err != nil {
		f.t.Fatal(err)
	}
	return p
}

func note(rel string) projfs.Note { return projfs.Note{Key: key, Path: rel, At: replacedAt} }

func (f *fixture) replace(rel, content string, p history.Proof) (projfs.Outcome, error) {
	return f.replaceWith(rel, projfs.Content{Bytes: []byte(content)}, p, f.store.Verify, note(rel))
}

func (f *fixture) replaceWith(rel string, c projfs.Content, p history.Proof, verify func(history.Proof) error, n projfs.Note) (projfs.Outcome, error) {
	out, err := f.dir.Replace(rel, c, p, verify, n)
	if err != nil {
		return out, fmt.Errorf("replace: %w", err)
	}
	return out, nil
}

func (f *fixture) leftovers() []projfs.Leftover {
	f.t.Helper()
	l, err := f.dir.Leftovers()
	if err != nil {
		f.t.Fatal(err)
	}
	return l
}
