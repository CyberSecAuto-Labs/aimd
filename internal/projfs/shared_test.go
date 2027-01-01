package projfs_test

import (
	"bytes"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"testing"
	"time"

	"golang.org/x/sys/unix"

	"github.com/CyberSecAuto-Labs/aimd/internal/projfs"
)

func addLine(line string) func([]byte) ([]byte, error) {
	return func(old []byte) ([]byte, error) {
		if bytes.Contains(old, []byte(line)) {
			return old, nil
		}
		return append(bytes.Clone(old), line...), nil
	}
}

// shared returns a Git project, the path of its exclude file and its staging folder.
func shared(t *testing.T) (d *projfs.Dir, path, stage string) {
	t.Helper()
	root := t.TempDir()
	git := filepath.Join(root, ".git")
	if err := os.Mkdir(git, 0o700); err != nil {
		t.Fatal(err)
	}
	return open(t, root, git), filepath.Join(git, "info", "exclude"), filepath.Join(git, "aimd")
}

func atSwap(d *projfs.Dir, f func()) {
	d.Step = func(name string) error {
		if name == "shared" {
			f()
		}
		return nil
	}
}

// contents returns what the files in a folder hold.
func contents(t *testing.T, dir string) []string {
	t.Helper()
	entries, err := os.ReadDir(dir)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		t.Fatal(err)
	}
	var out []string
	for _, e := range entries {
		b, err := os.ReadFile(filepath.Join(dir, e.Name()))
		if err != nil {
			t.Fatal(err)
		}
		out = append(out, string(b))
	}
	slices.Sort(out)
	return out
}

func wantShared(t *testing.T, path, want string) {
	t.Helper()
	if b, err := os.ReadFile(path); err != nil || string(b) != want {
		t.Errorf("%s = %q, %v; want %q", filepath.Base(path), b, err, want)
	}
}

func TestEditShared(t *testing.T) {
	d, path, stage := shared(t)
	if err := d.EditShared(projfs.Exclude, addLine("one\n")); err != nil {
		t.Fatal(err)
	}
	wantShared(t, path, "one\n")
	if err := os.Chmod(path, 0o640); err != nil {
		t.Fatal(err)
	}
	if err := d.EditShared(projfs.Exclude, addLine("two\n")); err != nil {
		t.Fatal(err)
	}
	wantShared(t, path, "one\ntwo\n")
	before, err := os.Stat(path)
	if err != nil || before.Mode().Perm() != 0o640 {
		t.Errorf("mode = %v, %v", before.Mode(), err)
	}
	if err := d.EditShared(projfs.Exclude, addLine("two\n")); err != nil {
		t.Fatal(err)
	}
	if after, err := os.Stat(path); err != nil || !os.SameFile(before, after) {
		t.Error("an edit that changes nothing rewrote the file")
	}
	if err := d.EditShared(projfs.Exclude, func([]byte) ([]byte, error) { return nil, nil }); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Lstat(path); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("the file is still there: %v", err)
	}
	if err := d.EditShared(projfs.Exclude, func([]byte) ([]byte, error) { return nil, nil }); err != nil {
		t.Errorf("deleting nothing: %v", err)
	}
	// What was displaced stays for a day.
	if got := contents(t, stage); !slices.Equal(got, []string{"one\n", "one\ntwo\n"}) {
		t.Errorf("kept: %q", got)
	}
	nothing := func([]byte) ([]byte, error) { return nil, nil }
	for _, c := range []struct {
		later time.Duration
		kept  int
	}{{23 * time.Hour, 2}, {25 * time.Hour, 0}} {
		d.Now = func() time.Time { return time.Now().Add(c.later) }
		if err := d.EditShared(projfs.Exclude, nothing); err != nil {
			t.Fatal(err)
		}
		if got := contents(t, stage); len(got) != c.kept {
			t.Errorf("after %v: %q", c.later, got)
		}
	}
}

func TestEditSharedKeepsOtherWriter(t *testing.T) {
	for name, start := range map[string]string{"existing file": "start\n", "new file": ""} {
		t.Run(name, func(t *testing.T) {
			d, path, _ := shared(t)
			if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
				t.Fatal(err)
			}
			if start != "" {
				if err := os.WriteFile(path, []byte(start), 0o600); err != nil {
					t.Fatal(err)
				}
			}
			once := false
			atSwap(d, func() {
				if !once {
					once = true
					if err := os.WriteFile(path, []byte(start+"theirs\n"), 0o600); err != nil {
						t.Error(err)
					}
				}
			})
			if err := d.EditShared(projfs.Exclude, addLine("ours\n")); err != nil {
				t.Fatal(err)
			}
			wantShared(t, path, start+"theirs\nours\n")
		})
	}
}

func TestEditSharedDeleteKeepsOtherWriter(t *testing.T) {
	d, path, _ := shared(t)
	if err := d.EditShared(projfs.Exclude, addLine("ours\n")); err != nil {
		t.Fatal(err)
	}
	once := false
	atSwap(d, func() {
		if !once {
			once = true
			if err := os.WriteFile(path, []byte("ours\ntheirs\n"), 0o600); err != nil {
				t.Error(err)
			}
		}
	})
	remove := func(old []byte) ([]byte, error) {
		if rest := bytes.Replace(old, []byte("ours\n"), nil, 1); len(rest) > 0 {
			return rest, nil
		}
		return nil, nil
	}
	if err := d.EditShared(projfs.Exclude, remove); err != nil {
		t.Fatal(err)
	}
	wantShared(t, path, "theirs\n")
}

// The version by somebody else may be one that must not be edited at all. It goes back
// to its place, and the error says why.
func TestEditSharedPutsBackWhatItMayNotEdit(t *testing.T) {
	refused := errors.New("not ours")
	for name, want := range map[string][]byte{"change": []byte("ours 2\n"), "delete": nil} {
		t.Run(name, func(t *testing.T) {
			d, path, _ := shared(t)
			if err := d.EditShared(projfs.Exclude, addLine("ours 1\n")); err != nil {
				t.Fatal(err)
			}
			once := false
			atSwap(d, func() {
				if !once {
					once = true
					if err := os.WriteFile(path, []byte("theirs\n"), 0o600); err != nil {
						t.Error(err)
					}
				}
			})
			err := d.EditShared(projfs.Exclude, func(old []byte) ([]byte, error) {
				if bytes.HasPrefix(old, []byte("ours")) {
					return want, nil
				}
				return nil, refused
			})
			if !errors.Is(err, refused) {
				t.Errorf("EditShared = %v", err)
			}
			wantShared(t, path, "theirs\n")
		})
	}
}

func TestEditSharedGivesUpWithoutLosingAnything(t *testing.T) {
	d, path, stage := shared(t)
	if err := d.EditShared(projfs.Exclude, addLine("start\n")); err != nil {
		t.Fatal(err)
	}
	n := byte('0')
	atSwap(d, func() {
		n++
		if err := os.WriteFile(path, []byte("their version "+string(n)+"\n"), 0o600); err != nil {
			t.Error(err)
		}
	})
	if err := d.EditShared(projfs.Exclude, addLine("ours\n")); err == nil {
		t.Fatal("no error although another program kept writing")
	}
	var kept []byte
	for _, dir := range []string{filepath.Dir(path), stage} {
		entries, _ := os.ReadDir(dir)
		for _, e := range entries {
			b, _ := os.ReadFile(filepath.Join(dir, e.Name()))
			kept = append(kept, b...)
		}
	}
	for v := byte('1'); v <= n; v++ {
		if !bytes.Contains(kept, []byte("their version "+string(v))) {
			t.Errorf("version %c is gone; kept:\n%s", v, kept)
		}
	}
}

func TestEditSharedRefuses(t *testing.T) {
	d, path, _ := shared(t)
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	target := filepath.Join(t.TempDir(), "elsewhere")
	if err := os.WriteFile(target, []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(target, path); err != nil {
		t.Fatal(err)
	}
	if err := d.EditShared(projfs.Exclude, addLine("ours\n")); err == nil {
		t.Error("a symlink was edited")
	}
	wantShared(t, target, "x")
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	stop := errors.New("damaged")
	if err := d.EditShared(projfs.Exclude, func([]byte) ([]byte, error) { return nil, stop }); !errors.Is(err, stop) {
		t.Errorf("err = %v", err)
	}
}

// An editor may keep a shared file open, and write to it before and after aimd's
// changes.
func TestEditSharedKeepsOpenWriter(t *testing.T) {
	d, path, _ := shared(t)
	if err := d.EditShared(projfs.Exclude, addLine("start\n")); err != nil {
		t.Fatal(err)
	}
	h, err := os.OpenFile(path, os.O_WRONLY|os.O_APPEND, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = h.Close() }()
	add := func(line string) {
		if _, err := h.WriteString(line); err != nil {
			t.Error(err)
		}
	}
	n := 0
	atSwap(d, func() {
		n++
		switch n {
		case 1:
			add("first\n")
		case 2:
			add("second\n")
		}
	})
	if err := d.EditShared(projfs.Exclude, addLine("ours\n")); err != nil {
		t.Fatal(err)
	}
	wantShared(t, path, "start\nfirst\nsecond\nours\n")
	if c, err := d.ChangedCopies(); err != nil || len(c) != 0 {
		t.Errorf("changed copies = %q, %v", c, err)
	}

	add("much later\n")
	d.Now = func() time.Time { return time.Now().Add(twoDays) }
	if err := d.EditShared(projfs.Exclude, addLine("ours\n")); err != nil {
		t.Fatal(err)
	}
	c, err := d.ChangedCopies()
	if err != nil || len(c) != 1 {
		t.Fatalf("changed copies = %q, %v", c, err)
	}
	wantShared(t, c[0], "start\nfirst\nsecond\nmuch later\n")
}

func TestSharedFilesStayInTheProject(t *testing.T) {
	for _, name := range []string{"info", "aimd"} {
		d, path, _ := shared(t)
		public := filepath.Join(d.Path(), "public")
		if err := os.Mkdir(public, 0o755); err != nil {
			t.Fatal(err)
		}
		link := filepath.Join(d.Path(), ".git", name)
		if err := os.Symlink(public, link); err != nil {
			t.Fatal(err)
		}
		if err := d.EditShared(projfs.Exclude, addLine("private\n")); err == nil {
			t.Errorf("%s: wrote through a symlink", name)
		}
		if got := contents(t, public); len(got) != 0 {
			t.Errorf("%s: in the public folder: %q", name, got)
		}
		_ = d.Close()
		if _, err := os.Lstat(link); err != nil {
			t.Errorf("%s: the user's symlink is gone", name)
		}
		if b, err := os.ReadFile(path); err == nil && len(b) != 0 {
			t.Errorf("%s: exclude = %q", name, b)
		}
	}
}

func TestReadShared(t *testing.T) {
	d, _, _ := shared(t)
	if b, err := d.ReadShared(projfs.SearchFile); err != nil || b != nil {
		t.Errorf("missing file = %q, %v", b, err)
	}
	if err := d.EditShared(projfs.SearchFile, addLine("x")); err != nil {
		t.Fatal(err)
	}
	if b, err := d.ReadShared(projfs.SearchFile); err != nil || string(b) != "x" {
		t.Errorf("ReadShared = %q, %v", b, err)
	}
	plain := open(t, t.TempDir(), "")
	if err := plain.EditShared(projfs.Exclude, addLine("x")); err == nil {
		t.Error("a plain folder has no exclude file")
	}
}

func TestSharedFileOnAnotherDisk(t *testing.T) {
	d, path, _ := shared(t)
	if err := d.EditShared(projfs.Exclude, addLine("x\n")); err != nil {
		t.Fatal(err)
	}
	d.FailExchange(unix.EXDEV)
	if err := d.EditShared(projfs.Exclude, addLine("y\n")); !errors.Is(err, projfs.ErrOtherDisk) {
		t.Errorf("err = %v, want ErrOtherDisk", err)
	}
	wantShared(t, path, "x\n")
}
