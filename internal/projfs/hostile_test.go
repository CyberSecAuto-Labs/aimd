package projfs_test

import (
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/CyberSecAuto-Labs/aimd/internal/history"
	"github.com/CyberSecAuto-Labs/aimd/internal/projfs"
)

const twoDays = 48 * time.Hour

// openForAppend returns a handle on a project file, as an editor may keep one.
func (f *fixture) openForAppend(rel string) *os.File {
	f.t.Helper()
	h, err := os.OpenFile(filepath.Join(f.root, rel), os.O_WRONLY|os.O_APPEND, 0)
	if err != nil {
		f.t.Fatal(err)
	}
	f.t.Cleanup(func() { _ = h.Close() })
	return h
}

func (f *fixture) rename(from, to string) {
	f.t.Helper()
	if err := os.Rename(filepath.Join(f.root, from), filepath.Join(f.root, to)); err != nil {
		f.t.Fatal(err)
	}
}

func TestDiscardKeepsWritesDuringTheCheck(t *testing.T) {
	t.Parallel()
	f := setup(t)
	f.write("a", "old", 0o644)
	p := f.prove("a", "old")
	h := f.openForAppend("a")
	if _, err := f.replace("a", "restored", p); err != nil {
		t.Fatal(err)
	}
	slow := func(p history.Proof) error {
		if _, err := h.WriteString(" late"); err != nil {
			t.Error(err)
		}
		return f.store.Verify(p)
	}
	if err := f.dir.Discard(f.leftovers()[0], p, slow, replacedAt.Add(twoDays)); err == nil {
		t.Error("Discard succeeded")
	}
	if l := f.leftovers(); len(l) != 1 || l[0].Content == nil || string(l[0].Content.Bytes) != "old late" {
		t.Errorf("leftovers = %+v, want the late write", l)
	}
}

func TestDiscardKeepsWritesUpToTheEnd(t *testing.T) {
	t.Parallel()
	for _, moment := range []string{"discard", "discarded"} {
		f := setup(t)
		f.write("a", "old", 0o644)
		p := f.prove("a", "old")
		h := f.openForAppend("a")
		if _, err := f.replace("a", "restored", p); err != nil {
			t.Fatal(err)
		}
		reached := false
		f.dir.Step = func(name string) error {
			if name == moment {
				reached = true
				_, err := h.WriteString(" late")
				return err //nolint:wrapcheck // a test
			}
			return nil
		}
		if err := f.dir.Discard(f.leftovers()[0], p, f.store.Verify, replacedAt.Add(twoDays)); err == nil || !reached {
			t.Errorf("%s: Discard = %v, reached: %v", moment, err, reached)
		}
		if l := f.leftovers(); len(l) != 1 || !l[0].Swapped || l[0].Content == nil || string(l[0].Content.Bytes) != "old late" {
			t.Errorf("%s: leftovers = %+v, want the late write", moment, l)
		}
	}
}

func TestLostNoteKeepsTheCopy(t *testing.T) {
	t.Parallel()
	f := setup(t)
	f.write("a", "current", 0o644)
	p := f.prove("a", "current")
	f.dir.Step = func(name string) error {
		if name == "swap" {
			f.write("a", "unsaved edit", 0o644)
		}
		return nil
	}
	out, err := f.replace("a", "restored", p)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(filepath.Join(filepath.Dir(out.Where), "note.json")); err != nil {
		t.Fatal(err)
	}
	l := f.leftovers()
	if len(l) != 1 || !l[0].Swapped || l[0].Content == nil || string(l[0].Content.Bytes) != "unsaved edit" {
		t.Fatalf("leftovers = %+v", l)
	}
	if err := f.dir.Discard(l[0], history.Proof{}, f.store.Verify, replacedAt.Add(twoDays)); err == nil {
		t.Error("Discard deleted an unsaved edit")
	}
	if b, err := os.ReadFile(out.Where); err != nil || string(b) != "unsaved edit" {
		t.Errorf("the copy = %q, %v", b, err)
	}
}

func TestStagingNameTakenByTheUser(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	mine := filepath.Join(root, projfs.PlainStaging)
	if err := os.WriteFile(mine, []byte("mine"), 0o600); err != nil {
		t.Fatal(err)
	}
	d := open(t, root, "")
	if err := d.CanSwap(); err == nil {
		t.Error("CanSwap used a file as its folder")
	}
	if err := d.Close(); err != nil {
		t.Fatal(err)
	}
	if b, err := os.ReadFile(mine); err != nil || string(b) != "mine" {
		t.Fatalf("the user's file = %q, %v", b, err)
	}

	if err := os.Remove(mine); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(mine, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := open(t, root, "").Close(); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(mine); err != nil {
		t.Errorf("a folder that aimd did not use is gone: %v", err)
	}
	for _, name := range []string{"try-1", "try-2"} {
		if err := os.WriteFile(filepath.Join(mine, name), []byte("mine"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	d = open(t, root, "")
	if err := d.CanSwap(); err != nil {
		t.Error(err)
	}
	_ = d.Close()
	entries, err := os.ReadDir(mine)
	if err != nil || len(entries) != 2 {
		t.Errorf("in the folder: %v, %v", entries, err)
	}
}

func TestRenamedParentIsRefused(t *testing.T) {
	t.Parallel()
	for _, kind := range []string{"create", "replace"} {
		f := setup(t)
		f.write("notes/a", "current", 0o644)
		p := f.prove("notes/a", "current")
		f.dir.Step = func(name string) error {
			if name == "swap" {
				f.rename("notes", "public")
			}
			return nil
		}
		var err error
		if kind == "create" {
			err = f.dir.Create("notes/new", projfs.Content{Bytes: []byte("private")}, note("notes/new"))
		} else {
			_, err = f.replace("notes/a", "private", p)
		}
		if err == nil {
			t.Errorf("%s: went on in a renamed folder", kind)
		}
		if got := f.read("public/a"); got != "current" {
			t.Errorf("%s: content = %q", kind, got)
		}
		if _, err := os.Lstat(filepath.Join(f.root, "public/new")); !errors.Is(err, os.ErrNotExist) {
			t.Errorf("%s: the new file is in the renamed folder", kind)
		}
		if l := f.leftovers(); len(l) != 0 {
			t.Errorf("%s: leftovers = %+v", kind, l)
		}
	}
}

func TestReplacedProjectGetsNothing(t *testing.T) {
	t.Parallel()
	f := setup(t)
	f.write("a", "current", 0o644)
	p := f.prove("a", "current")
	other := t.TempDir()
	if err := os.Mkdir(filepath.Join(other, ".git"), 0o700); err != nil {
		t.Fatal(err)
	}
	f.dir.Step = func(name string) error {
		if name == "stage" {
			if err := os.Rename(f.root, f.root+"-moved"); err != nil {
				t.Error(err)
			}
			if err := os.Symlink(other, f.root); err != nil {
				t.Error(err)
			}
		}
		return nil
	}
	_, _ = f.replace("a", "restored", p) // may finish in the moved project, or stop
	if entries, err := os.ReadDir(filepath.Join(other, ".git")); err != nil || len(entries) != 0 {
		t.Errorf("in the other project: %v, %v", entries, err)
	}
}

func TestCanSwapLooksAtTheNearestFolder(t *testing.T) {
	t.Parallel()
	f := setup(t)
	f.write("mounted/x", "", 0o644)
	f.dir.MountAt(filepath.Join(f.root, "mounted"))
	if err := f.dir.CanSwap("a", "other/new/a"); err != nil {
		t.Errorf("CanSwap = %v", err)
	}
	for _, rel := range []string{"mounted/x", "mounted/new/a", "mounted/new/deep/a"} {
		if err := f.dir.CanSwap(rel); !errors.Is(err, projfs.ErrOtherDisk) {
			t.Errorf("CanSwap(%s) = %v, want ErrOtherDisk", rel, err)
		}
	}
}

func TestFlushReportsFailure(t *testing.T) {
	t.Parallel()
	r, w, err := os.Pipe() // a pipe cannot be flushed
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = errors.Join(r.Close(), w.Close()) }()
	if err := projfs.Flush(w); err == nil {
		t.Error("a failed flush was accepted")
	}
}

func TestGuardStopsAtTheLastMoment(t *testing.T) {
	t.Parallel()
	f := setup(t)
	f.write("a", "current", 0o644)
	p := f.prove("a", "current")
	visible := errors.New("git would show it")
	f.dir.Guard = func(string) error { return visible }
	if _, err := f.replace("a", "restored", p); !errors.Is(err, visible) {
		t.Errorf("Replace = %v", err)
	}
	if err := f.dir.Create("new/b", projfs.Content{}, note("new/b")); !errors.Is(err, visible) {
		t.Errorf("Create = %v", err)
	}
	if got := f.read("a"); got != "current" {
		t.Errorf("content = %q", got)
	}
	if _, err := os.Lstat(filepath.Join(f.root, "new/b")); !errors.Is(err, os.ErrNotExist) {
		t.Error("the file was created")
	}
	if l := f.leftovers(); len(l) != 0 {
		t.Errorf("leftovers = %+v", l)
	}
}
