package projfs_test

import (
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"

	"golang.org/x/sys/unix"

	"github.com/CyberSecAuto-Labs/aimd/internal/history"
	"github.com/CyberSecAuto-Labs/aimd/internal/projfs"
)

func TestReplace(t *testing.T) {
	t.Parallel()
	f := setup(t)
	f.write("notes/a", "current", 0o644)
	out, err := f.replace("notes/a", "restored", f.prove("notes/a", "current"))
	if err != nil {
		t.Fatal(err)
	}
	if !out.Expected || out.Displaced != nil {
		t.Errorf("outcome = %+v, want the expected file displaced", out)
	}
	if got := f.read("notes/a"); got != "restored" {
		t.Errorf("content = %q", got)
	}
	l := f.leftovers()
	if len(l) != 1 || !l[0].Swapped || l[0].Content == nil || string(l[0].Content.Bytes) != "current" || l[0].Note.ID != out.NoteID ||
		l[0].Note.Path != "notes/a" || l[0].Note.Key != key || !l[0].Note.At.Equal(replacedAt) {
		t.Fatalf("leftovers = %+v", l)
	}
	if b, err := os.ReadFile(l[0].Where); err != nil || string(b) != "current" {
		t.Errorf("Where = %s: %q, %v", l[0].Where, b, err)
	}
}

func TestReplaceKeepsLateEdit(t *testing.T) {
	t.Parallel()
	f := setup(t)
	f.write("a", "current", 0o644)
	p := f.prove("a", "current")
	f.dir.Step = func(name string) error {
		if name == "swap" {
			f.write("a", "late edit", 0o644)
		}
		return nil
	}
	out, err := f.replace("a", "restored", p)
	if err != nil {
		t.Fatal(err)
	}
	if out.Expected || out.Displaced == nil || string(out.Displaced.Bytes) != "late edit" {
		t.Errorf("outcome = %+v, want the late edit", out)
	}
	if got := f.read("a"); got != "restored" {
		t.Errorf("content = %q", got)
	}
	if b, err := os.ReadFile(out.Where); err != nil || string(b) != "late edit" {
		t.Errorf("Where = %q, %v", b, err)
	}
}

func TestReplaceStoppedBeforeTheSwap(t *testing.T) {
	t.Parallel()
	f := setup(t)
	f.write("a", "current", 0o644)
	p := f.prove("a", "current")
	stop := errors.New("stop")
	for _, step := range []string{"stage", "note", "swap"} {
		f.dir.Step = func(name string) error {
			if name == step {
				return stop
			}
			return nil
		}
		if _, err := f.replace("a", "restored", p); !errors.Is(err, stop) {
			t.Fatalf("%s: err = %v", step, err)
		}
		if got := f.read("a"); got != "current" {
			t.Errorf("%s: content = %q, want it untouched", step, got)
		}
	}
	// What was prepared is only a copy of a save, so it can go at once.
	for _, l := range f.leftovers() {
		if l.Swapped {
			t.Errorf("leftover claims a swap: %+v", l)
		}
		if err := f.dir.Discard(l, history.Proof{}, f.store.Verify, replacedAt); err != nil {
			t.Error(err)
		}
	}
	if l := f.leftovers(); len(l) != 0 {
		t.Errorf("still there: %+v", l)
	}
}

func TestReplaceStoppedAfterTheSwap(t *testing.T) {
	t.Parallel()
	f := setup(t)
	f.write("a", "current", 0o644)
	p := f.prove("a", "current")
	f.dir.Step = func(name string) error {
		if name == "swapped" {
			return errors.New("stop")
		}
		return nil
	}
	if _, err := f.replace("a", "restored", p); err == nil {
		t.Fatal("no error")
	}
	l := f.leftovers()
	if len(l) != 1 || !l[0].Swapped || string(l[0].Content.Bytes) != "current" {
		t.Fatalf("leftovers = %+v, want the displaced copy", l)
	}
	if m := f.mode("a").Perm(); m != 0o600 {
		t.Errorf("mode = %o; a half-finished restore must stay private", m)
	}
}

func TestLateWriterIsNotLost(t *testing.T) {
	t.Parallel()
	f := setup(t)
	f.write("a", "current", 0o644)
	p := f.prove("a", "current")
	h, err := os.OpenFile(filepath.Join(f.root, "a"), os.O_WRONLY|os.O_APPEND, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = h.Close() }()
	if _, err := f.replace("a", "restored", p); err != nil {
		t.Fatal(err)
	}
	if _, err := h.WriteString(" and more"); err != nil {
		t.Fatal(err)
	}
	l := f.leftovers()
	if len(l) != 1 || string(l[0].Content.Bytes) != "current and more" {
		t.Fatalf("leftovers = %+v", l)
	}
	later := replacedAt.Add(48 * time.Hour)
	if err := f.dir.Discard(l[0], p, f.store.Verify, later); err == nil {
		t.Error("Discard accepted a proof for other content")
	}
	if len(f.leftovers()) != 1 {
		t.Fatal("the late edit is gone")
	}
	if err := f.dir.Discard(l[0], f.prove("a", "current and more"), f.store.Verify, later); err != nil {
		t.Errorf("Discard with the right proof: %v", err)
	}
}

func TestDiscardWaitsADay(t *testing.T) {
	t.Parallel()
	f := setup(t)
	f.write("a", "current", 0o644)
	p := f.prove("a", "current")
	if _, err := f.replace("a", "restored", p); err != nil {
		t.Fatal(err)
	}
	l := f.leftovers()[0]
	if err := f.dir.Discard(l, p, f.store.Verify, replacedAt.Add(23*time.Hour)); !errors.Is(err, projfs.ErrTooSoon) {
		t.Errorf("after 23 h: %v, want ErrTooSoon", err)
	}
	if err := f.dir.Discard(l, history.Proof{}, f.store.Verify, replacedAt.Add(25*time.Hour)); err == nil {
		t.Error("Discard without a proof succeeded")
	}
	refuse := func(history.Proof) error { return errors.New("not on the branch") }
	if err := f.dir.Discard(l, p, refuse, replacedAt.Add(25*time.Hour)); err == nil {
		t.Error("Discard ignored a failed check")
	}
	if len(f.leftovers()) != 1 {
		t.Fatal("the copy is gone")
	}
	if err := f.dir.Discard(l, p, f.store.Verify, replacedAt.Add(25*time.Hour)); err != nil {
		t.Errorf("after 25 h: %v", err)
	}
	if len(f.leftovers()) != 0 {
		t.Error("the copy is still there")
	}
}

func TestDiscardNeverRemovesFolders(t *testing.T) {
	t.Parallel()
	f := setup(t)
	f.write("a", "current", 0o644)
	p := f.prove("a", "current")
	f.dir.Step = func(name string) error {
		if name == "swap" {
			if err := os.Remove(filepath.Join(f.root, "a")); err != nil {
				t.Error(err)
			}
			f.write("a/inside", "precious", 0o644)
		}
		return nil
	}
	out, err := f.replace("a", "restored", p)
	if err != nil {
		t.Fatal(err)
	}
	if out.Expected || out.Displaced != nil {
		t.Errorf("outcome = %+v", out)
	}
	l := f.leftovers()
	if len(l) != 1 || l[0].Content != nil || !l[0].Swapped {
		t.Fatalf("leftovers = %+v", l)
	}
	if err := f.dir.Discard(l[0], p, f.store.Verify, replacedAt.Add(48*time.Hour)); err == nil {
		t.Error("Discard removed a folder")
	}
	if b, err := os.ReadFile(filepath.Join(l[0].Where, "inside")); err != nil || string(b) != "precious" {
		t.Errorf("inside = %q, %v", b, err)
	}
}

func TestReplaceNeedsProof(t *testing.T) {
	t.Parallel()
	f := setup(t)
	f.write("a", "current", 0o644)
	f.write("b", "other", 0o644)
	refuse := func(history.Proof) error { return errors.New("not on the branch") }
	good := f.prove("a", "current")
	for name, try := range map[string]func() error{
		"zero":            func() error { _, err := f.replace("a", "new", history.Proof{}); return err },
		"another path":    func() error { _, err := f.replace("a", "new", f.prove("b", "current")); return err },
		"another content": func() error { _, err := f.replace("a", "new", f.prove("a", "older")); return err },
		"failed check": func() error {
			_, err := f.dir.Replace("a", projfs.Content{Bytes: []byte("new")}, good, refuse, note("a"))
			return err
		},
		"another note": func() error {
			_, err := f.dir.Replace("a", projfs.Content{Bytes: []byte("new")}, good, f.store.Verify, note("b"))
			return err
		},
	} {
		if err := try(); err == nil {
			t.Errorf("%s: Replace succeeded", name)
		}
		if got := f.read("a"); got != "current" {
			t.Fatalf("%s: content = %q", name, got)
		}
	}
	if l := f.leftovers(); len(l) != 0 {
		t.Errorf("leftovers = %+v", l)
	}
}

func TestSwappedFolderIsNotFollowed(t *testing.T) {
	t.Parallel()
	f := setup(t)
	other := t.TempDir()
	if err := os.WriteFile(filepath.Join(other, "a"), []byte("current"), 0o600); err != nil {
		t.Fatal(err)
	}
	f.write("notes/a", "current", 0o644)
	p := f.prove("notes/a", "current")
	if err := os.Rename(filepath.Join(f.root, "notes"), filepath.Join(f.root, "moved")); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(other, filepath.Join(f.root, "notes")); err != nil {
		t.Fatal(err)
	}
	if _, err := f.replace("notes/a", "restored", p); err == nil {
		t.Error("Replace followed a symlink")
	}
	if err := f.dir.Create("notes/new", projfs.Content{Bytes: []byte("x")}, note("notes/new")); err == nil {
		t.Error("Create followed a symlink")
	}
	if _, err := f.dir.Read("notes/a", 100); err == nil {
		t.Error("Read followed a symlink")
	}
	if entries, err := os.ReadDir(other); err != nil || len(entries) != 1 {
		t.Errorf("the other folder has %v, %v", entries, err)
	}
	if b, err := os.ReadFile(filepath.Join(other, "a")); err != nil || string(b) != "current" {
		t.Errorf("the other project's file = %q, %v", b, err)
	}
}

func TestCreateRefusesNewcomer(t *testing.T) {
	t.Parallel()
	f := setup(t)
	f.dir.Step = func(name string) error {
		if name == "swap" {
			f.write("d/a", "newcomer", 0o644)
		}
		return nil
	}
	if err := f.dir.Create("d/a", projfs.Content{Bytes: []byte("x")}, note("d/a")); !errors.Is(err, projfs.ErrExists) {
		t.Errorf("Create = %v, want ErrExists", err)
	}
	if got := f.read("d/a"); got != "newcomer" {
		t.Errorf("content = %q", got)
	}
	if l := f.leftovers(); len(l) != 0 {
		t.Errorf("leftovers = %+v", l)
	}
}

func TestPermissions(t *testing.T) {
	t.Parallel()
	f := setup(t)
	f.write("a", "current", 0o644)
	if _, err := f.replace("a", "restored", f.prove("a", "current")); err != nil {
		t.Fatal(err)
	}
	if m := f.mode("a").Perm(); m != 0o644 {
		t.Errorf("replaced file: %o, want 644", m)
	}
	// Whether a file is executable is saved, so a restore brings it back.
	f.write("s", "current", 0o644)
	if _, err := f.dir.Replace("s", projfs.Content{Bytes: []byte("x"), Exec: true}, f.prove("s", "current"), f.store.Verify, note("s")); err != nil {
		t.Fatal(err)
	}
	if m := f.mode("s").Perm(); m != 0o755 {
		t.Errorf("replaced by an executable: %o, want 755", m)
	}
	for exec, want := range map[bool]os.FileMode{false: 0o600, true: 0o700} {
		rel := "new/x" + want.String()
		if err := f.dir.Create(rel, projfs.Content{Bytes: []byte("x"), Exec: exec}, note(rel)); err != nil {
			t.Fatal(err)
		}
		if m := f.mode(rel).Perm(); m != want {
			t.Errorf("new file: %o, want %o", m, want)
		}
	}
	if m := f.mode("new").Perm(); m != 0o700 {
		t.Errorf("new folder: %o, want 700", m)
	}
	if l := f.leftovers(); len(l) != 2 {
		t.Errorf("a created file must leave nothing behind: %+v", l)
	}
}

func TestCanSwap(t *testing.T) {
	t.Parallel()
	f := setup(t)
	if err := f.dir.CanSwap("a", "missing/b"); err != nil {
		t.Errorf("CanSwap = %v", err)
	}
	if entries, err := os.ReadDir(filepath.Join(f.root, ".git", "aimd")); err != nil || len(entries) != 0 {
		t.Errorf("left behind: %v, %v", entries, err)
	}
}

func TestCanSwapFailsAcrossDisks(t *testing.T) {
	t.Parallel()
	f := setup(t)
	f.write("a", "current", 0o644)
	f.dir.FailExchange(unix.EXDEV)
	if err := f.dir.CanSwap(); err == nil {
		t.Error("CanSwap = nil")
	}
	if _, err := f.replace("a", "restored", f.prove("a", "current")); err == nil {
		t.Error("Replace succeeded without a swap")
	}
	if got := f.read("a"); got != "current" {
		t.Errorf("content = %q", got)
	}
	if l := f.leftovers(); len(l) != 0 {
		t.Errorf("leftovers = %+v", l)
	}
}

func TestPlainFolderStaging(t *testing.T) {
	t.Parallel()
	f := setup(t)
	root := t.TempDir()
	d := open(t, root, "")
	if err := os.WriteFile(filepath.Join(root, "a"), []byte("current"), 0o600); err != nil {
		t.Fatal(err)
	}
	p := f.prove("a", "current")
	if err := d.CanSwap(); err != nil {
		t.Fatal(err)
	}
	if err := d.Close(); err != nil {
		t.Fatal(err)
	}
	if entries, _ := os.ReadDir(root); len(entries) != 1 {
		t.Errorf("an unused staging folder stays: %v", entries)
	}
	d = open(t, root, "")
	if _, err := d.Replace("a", projfs.Content{Bytes: []byte("new")}, p, f.store.Verify, note("a")); err != nil {
		t.Fatal(err)
	}
	fi, err := os.Stat(filepath.Join(root, ".aimd-restore"))
	if err != nil || fi.Mode().Perm() != 0o700 {
		t.Errorf("staging folder: %v, %v", fi, err)
	}
	if l, err := d.Leftovers(); err != nil || len(l) != 1 {
		t.Errorf("leftovers = %+v, %v", l, err)
	}
}

func TestDamagedNoteIsReportedNotDeleted(t *testing.T) {
	t.Parallel()
	f := setup(t)
	f.write("a", "current", 0o644)
	p := f.prove("a", "current")
	out, err := f.replace("a", "restored", p)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(filepath.Dir(out.Where), "note.json"), []byte("{"), 0o600); err != nil {
		t.Fatal(err)
	}
	l := f.leftovers()
	if len(l) != 1 || !l[0].Swapped || string(l[0].Content.Bytes) != "current" {
		t.Fatalf("leftovers = %+v", l)
	}
	if err := f.dir.Discard(l[0], p, f.store.Verify, replacedAt.Add(1000*time.Hour)); err == nil {
		t.Error("Discard trusted a damaged note")
	}
}
