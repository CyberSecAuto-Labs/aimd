package testkit

import (
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"golang.org/x/sys/unix"

	"github.com/CyberSecAuto-Labs/aimd/internal/capture"
	"github.com/CyberSecAuto-Labs/aimd/internal/engine"
	"github.com/CyberSecAuto-Labs/aimd/internal/history"
	"github.com/CyberSecAuto-Labs/aimd/internal/home"
)

// Folder is a project folder.
type Folder struct {
	T    testing.TB
	Root string
	Key  string // its key in the store
}

// World is a machine with two projects, a Git repository and a plain folder, whose
// private store pushes to a local bare repository.
type World struct {
	T      testing.TB
	Home   string
	Remote string
	Git    *Folder
	Plain  *Folder
	// Now is the time the engine sees.
	Now time.Time
	Ask capture.Asker
}

// NewWorld returns a world in which nothing is tracked yet.
func NewWorld(t testing.TB) *World {
	t.Helper()
	return newWorld(t, t.TempDir())
}

func newWorld(t testing.TB, dir string) *World {
	t.Helper()
	base, err := filepath.EvalSymlinks(dir)
	if err != nil {
		t.Fatal(err)
	}
	w := &World{T: t, Home: filepath.Join(base, "aimd"), Remote: filepath.Join(base, "remote.git"), Now: time.Now()}
	Git(t, base, "init", "-q", "--bare", "-b", "main", w.Remote)
	w.Git = &Folder{T: t, Root: filepath.Join(base, "app"), Key: "example.com~me~app"}
	w.Plain = &Folder{T: t, Root: filepath.Join(base, "plain")}
	for _, f := range []*Folder{w.Git, w.Plain} {
		if err := os.Mkdir(f.Root, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	Git(t, w.Git.Root, "init", "-q", "-b", "main")
	Git(t, w.Git.Root, "remote", "add", "origin", "https://example.com/me/app.git")
	if _, err := history.Init(w.StoreDir(), w.Remote); err != nil {
		t.Fatal(err)
	}
	return w
}

// Template builds a world once and hands out copies of it.
type Template struct {
	Build func(w *World)

	once  sync.Once
	world *World
}

// New returns a fresh copy of the template's world.
func (tp *Template) New(t testing.TB) *World {
	t.Helper()
	tp.once.Do(func() {
		dir, err := os.MkdirTemp("", "world-*") // removed with the folder Main made
		if err != nil {
			t.Fatal(err)
		}
		w := newWorld(t, dir)
		tp.Build(w)
		tp.world = w
	})
	if tp.world == nil {
		t.Fatal("the template could not be built")
	}
	return tp.world.copy(t)
}

// copy returns a copy of the world in other folders, as if everything had been made
// there.
func (w *World) copy(t testing.TB) *World {
	t.Helper()
	base, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	flags := "-Rp"
	if runtime.GOOS == "darwin" {
		flags = "-Rpc" // shares the content on disk
	}
	from := filepath.Dir(w.Home)
	if out, err := exec.Command("cp", flags, from+"/.", base).CombinedOutput(); err != nil {
		t.Fatalf("copying the world: %v\n%s", err, out)
	}
	at := func(path string) string { return filepath.Join(base, strings.TrimPrefix(path, from)) }
	c := &World{T: t, Home: at(w.Home), Remote: at(w.Remote), Now: w.Now, Ask: w.Ask,
		Git:   &Folder{T: t, Root: at(w.Git.Root), Key: w.Git.Key},
		Plain: &Folder{T: t, Root: at(w.Plain.Root), Key: w.Plain.Key},
	}
	Git(t, c.StoreDir(), "config", "remote.origin.url", c.Remote)
	record, err := home.LoadRecord(c.Home)
	if err != nil {
		t.Fatal(err)
	}
	for key, place := range record.Projects {
		var st unix.Stat_t
		place.Path = at(place.Path)
		if err := unix.Stat(place.Path, &st); err != nil {
			t.Fatal(err)
		}
		place.Ino = st.Ino
		record.Projects[key] = place
	}
	if err := record.Save(c.Home); err != nil {
		t.Fatal(err)
	}
	return c
}

// StoreDir is the folder of the private store.
func (w *World) StoreDir() string { return filepath.Join(w.Home, "store") }

// Engine returns a new engine, as a newly started aimd would have.
func (w *World) Engine() *engine.Engine {
	w.T.Helper()
	s, err := history.Open(w.StoreDir(), w.Remote)
	if err != nil {
		w.T.Fatalf("opening the store: %v", err)
	}
	return &engine.Engine{Home: w.Home, Store: s, Machine: "laptop", Ask: w.Ask, Now: func() time.Time { return w.Now }}
}

// Project returns the project at a folder.
func (w *World) Project(e *engine.Engine, f *Folder) engine.Project {
	w.T.Helper()
	p, _, err := e.ProjectFor(f.Root)
	if err != nil {
		w.T.Fatalf("ProjectFor(%s): %v", f.Root, err)
	}
	return p
}

// Track tracks paths of a folder and fails the test if that does not work.
func (w *World) Track(f *Folder, paths ...string) engine.Report {
	w.T.Helper()
	var full []string
	for _, p := range paths {
		full = append(full, filepath.Join(f.Root, p))
	}
	if f.Key == "" {
		// The first track in a plain folder makes the current folder the project.
		defer chdir(w.T, f.Root)()
	}
	e := w.Engine()
	r, err := e.Track(full)
	if err != nil {
		w.T.Fatalf("Track(%q): %v", paths, err)
	}
	if f.Key == "" {
		f.Key = w.Project(e, f).Key
	}
	return r
}

// cwd guards the current folder, which all tests of a process share.
var cwd sync.Mutex

func chdir(t testing.TB, dir string) (undo func()) {
	t.Helper()
	cwd.Lock()
	old, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Chdir(dir); err != nil {
		t.Fatal(err)
	}
	return func() {
		defer cwd.Unlock()
		if err := os.Chdir(old); err != nil {
			t.Error(err)
		}
	}
}

// Save saves a folder and fails the test if that does not work.
func (w *World) Save(f *Folder) engine.Report {
	w.T.Helper()
	e := w.Engine()
	r, err := e.Save(w.Project(e, f), "save")
	if err != nil {
		w.T.Fatalf("Save(%s): %v", f.Root, err)
	}
	return r
}

// Saved returns what the store's branch holds for a folder, read with plain git.
func (w *World) Saved(f *Folder) map[string]string {
	w.T.Helper()
	return BranchFiles(w.T, w.StoreDir(), f.Key)
}

// WantSaved checks Saved.
func (w *World) WantSaved(f *Folder, want map[string]string) {
	w.T.Helper()
	if got := w.Saved(f); !maps.Equal(got, want) {
		w.T.Errorf("saved files = %q\nwant %q", got, want)
	}
}

// Write creates or changes a file.
func (f *Folder) Write(rel, content string) {
	f.T.Helper()
	p := filepath.Join(f.Root, rel)
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		f.T.Fatal(err)
	}
	if err := os.WriteFile(p, []byte(content), 0o600); err != nil {
		f.T.Fatal(err)
	}
}

// Remove deletes files or folders.
func (f *Folder) Remove(rels ...string) {
	f.T.Helper()
	for _, rel := range rels {
		if err := os.RemoveAll(filepath.Join(f.Root, rel)); err != nil {
			f.T.Fatal(err)
		}
	}
}

// Read returns a file's content, or "(missing)".
func (f *Folder) Read(rel string) string {
	f.T.Helper()
	b, err := os.ReadFile(filepath.Join(f.Root, rel))
	if errors.Is(err, fs.ErrNotExist) {
		return "(missing)"
	}
	if err != nil {
		f.T.Fatal(err)
	}
	return string(b)
}

// Snapshot describes everything in a folder: names, types, permissions and content.
// Inside .git only info/exclude and aimd's folder count, because git itself writes
// the rest.
func (f *Folder) Snapshot() map[string]string {
	f.T.Helper()
	found := map[string]string{}
	err := filepath.WalkDir(f.Root, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel := strings.TrimPrefix(strings.TrimPrefix(p, f.Root), "/")
		if in, ok := strings.CutPrefix(rel, ".git/"); ok && in != "info" && in != "info/exclude" && !strings.HasPrefix(in, "aimd") {
			if d.IsDir() {
				return fs.SkipDir
			}
			return nil
		}
		text, err := describe(p)
		found[rel] = text
		return err
	})
	if err != nil {
		f.T.Fatal(err)
	}
	return found
}

func describe(path string) (string, error) {
	var content []byte
	fi, err := os.Lstat(path)
	if err == nil && fi.Mode().IsRegular() {
		content, err = os.ReadFile(path)
	}
	to := ""
	if err == nil && fi.Mode()&fs.ModeSymlink != 0 {
		to, err = os.Readlink(path)
	}
	if err != nil {
		return "", fmt.Errorf("looking at %s: %w", path, err)
	}
	return fi.Mode().String() + " " + string(content) + to, nil
}

// Diff lists the entries in which two snapshots differ.
func Diff(a, b map[string]string) []string {
	var out []string
	for k, v := range a {
		if b[k] != v {
			out = append(out, fmt.Sprintf("%s: %q became %q", k, v, b[k]))
		}
	}
	for k, v := range b {
		if _, ok := a[k]; !ok {
			out = append(out, fmt.Sprintf("%s: new, %q", k, v))
		}
	}
	slices.Sort(out)
	return out
}

// Contents returns everything a folder's file was ever saved with, read with plain
// git from the history of the store's branch.
func (w *World) Contents(f *Folder, rel string) []string {
	w.T.Helper()
	path := "projects/" + f.Key + "/files/" + rel
	var ids []string
	for _, line := range strings.Split(Git(w.T, w.StoreDir(), "log", "--first-parent", "--format=", "--raw", "--no-abbrev", "--no-renames", "-z", "main", "--", path), "\x00") {
		if fields := strings.Fields(line); strings.HasPrefix(line, ":") && len(fields) == 5 && fields[4] != "D" {
			ids = append(ids, fields[3])
		}
	}
	slices.Sort(ids)
	found := Blobs(w.T, w.StoreDir(), slices.Compact(ids))
	slices.Sort(found)
	return found
}

// Reopen returns the world that another process made in base, with these keys.
func Reopen(t testing.TB, base, gitKey, plainKey string) *World {
	t.Helper()
	return &World{T: t, Home: filepath.Join(base, "aimd"), Remote: filepath.Join(base, "remote.git"), Now: time.Now(),
		Git:   &Folder{T: t, Root: filepath.Join(base, "app"), Key: gitKey},
		Plain: &Folder{T: t, Root: filepath.Join(base, "plain"), Key: plainKey},
	}
}

// SaveElsewhere saves a file of a folder as another machine would: its commit is on
// the remote, and this machine does not know it yet.
func (w *World) SaveElsewhere(f *Folder, rel, content string) {
	w.T.Helper()
	other := filepath.Join(w.T.TempDir(), "store")
	Git(w.T, filepath.Dir(other), "clone", "-q", w.Remote, other)
	file := filepath.Join("projects", f.Key, "files", rel)
	(&Folder{T: w.T, Root: other}).Write(file, content)
	Git(w.T, other, "add", "--", file)
	Git(w.T, other, "commit", "-q", "-m", "save\n\nAimd-Verb: save\nAimd-Machine: desktop")
	Git(w.T, other, "push", "-q", "origin", "HEAD:main")
}
