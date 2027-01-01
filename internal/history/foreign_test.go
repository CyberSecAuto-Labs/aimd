package history_test

import (
	"errors"
	"os"
	"path/filepath"
	"testing"

	"github.com/CyberSecAuto-Labs/aimd/internal/history"
	"github.com/CyberSecAuto-Labs/aimd/internal/testkit"
)

// A repository that others can read, such as the one of a project, must never get
// private files.
func TestInitRefusesForeignRepositories(t *testing.T) {
	t.Parallel()
	for name, c := range map[string]struct {
		files  map[string]string
		refuse bool
	}{
		"a project":                    {map[string]string{"main.go": "package main"}, true},
		"only a readme":                {map[string]string{"README.md": "hello"}, true},
		"a projects folder of its own": {map[string]string{"projects/web/index.html": "hi"}, true},
		"a project.json of its own":    {map[string]string{"projects/web/project.json": `{"name": "web"}`}, true},
		"emptied":                      {nil, false},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			remote := testkit.NewRemote(t)
			work := filepath.Join(t.TempDir(), "work")
			testkit.Git(t, filepath.Dir(work), "clone", "-q", remote, work)
			for p, content := range c.files {
				full := filepath.Join(work, p)
				if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(full, []byte(content), 0o600); err != nil {
					t.Fatal(err)
				}
			}
			testkit.Git(t, work, "add", "-A")
			testkit.Git(t, work, "commit", "-q", "--allow-empty", "-m", "start")
			testkit.Git(t, work, "push", "-q", "origin", "HEAD:main")

			dir := filepath.Join(t.TempDir(), "store")
			_, err := history.Init(dir, remote)
			if !c.refuse {
				if err != nil {
					t.Fatalf("Init: %v", err)
				}
				return
			}
			if !errors.Is(err, history.ErrForeign) {
				t.Fatalf("Init = %v, want ErrForeign", err)
			}
			if _, err := os.Lstat(dir); !errors.Is(err, os.ErrNotExist) {
				t.Errorf("a refused repository left a store behind: %v", err)
			}
		})
	}
}

// Somebody may add a readme to the private repository on the web.
func TestInitAcceptsAStoreWithOtherFiles(t *testing.T) {
	t.Parallel()
	remote := testkit.NewRemote(t)
	s := newStore(t, remote)
	save(t, s, key, map[string]string{"AGENTS.md": "x"})
	push(t, s, history.Pushed)
	work := filepath.Join(t.TempDir(), "work")
	testkit.Git(t, filepath.Dir(work), "clone", "-q", remote, work)
	if err := os.WriteFile(filepath.Join(work, "README.md"), []byte("mine"), 0o600); err != nil {
		t.Fatal(err)
	}
	testkit.Git(t, work, "add", "-A")
	testkit.Git(t, work, "commit", "-q", "-m", "readme")
	testkit.Git(t, work, "push", "-q", "origin", "HEAD:main")
	newStore(t, remote)
}
