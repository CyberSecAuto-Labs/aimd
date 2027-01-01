package projfs_test

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"testing"

	"golang.org/x/sys/unix"

	"github.com/CyberSecAuto-Labs/aimd/internal/projfs"
)

func TestRead(t *testing.T) {
	t.Parallel()
	f := setup(t)
	f.write("d/a", "hello", 0o644)
	f.write("run", "#!", 0o755)
	if c, err := f.dir.Read("d/a", 5); err != nil || string(c.Bytes) != "hello" || c.Exec {
		t.Errorf("Read = %+v, %v", c, err)
	}
	if c, err := f.dir.Read("run", 5); err != nil || !c.Exec {
		t.Errorf("Read = %+v, %v", c, err)
	}
	if _, err := f.dir.Read("d/a", 4); !errors.Is(err, projfs.ErrTooBig) {
		t.Errorf("over the limit: %v", err)
	}
	if _, err := f.dir.Read("d", 5); !errors.Is(err, projfs.ErrNotFile) {
		t.Errorf("a folder: %v", err)
	}
	if _, err := f.dir.Read("nope", 5); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("a missing file: %v", err)
	}
	if err := os.Symlink("run", filepath.Join(f.root, "link")); err != nil {
		t.Fatal(err)
	}
	if _, err := f.dir.Read("link", 5); !errors.Is(err, projfs.ErrNotFile) {
		t.Errorf("a symlink: %v", err)
	}
	if err := unix.Mkfifo(filepath.Join(f.root, "pipe"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := f.dir.Read("pipe", 5); !errors.Is(err, projfs.ErrNotFile) {
		t.Errorf("a pipe: %v", err)
	}
	for _, bad := range []string{"", "../x", "/etc/hosts", "a/../b", "."} {
		if _, err := f.dir.Read(bad, 5); err == nil {
			t.Errorf("Read(%q) succeeded", bad)
		}
	}
}

func TestReadDetectsChange(t *testing.T) {
	t.Parallel()
	f := setup(t)
	f.write("a", "x", 0o644)
	reads := 0
	f.dir.Step = func(name string) error {
		if name == "read" {
			reads++
			f.write("a", f.read("a")+"x", 0o644)
		}
		return nil
	}
	if _, err := f.dir.Read("a", 100); !errors.Is(err, projfs.ErrChanging) {
		t.Errorf("Read = %v, want ErrChanging", err)
	}
	if reads < 2 {
		t.Errorf("read %d times, want a retry", reads)
	}
	// It settles after the first try.
	reads = 0
	f.dir.Step = func(name string) error {
		if name == "read" && reads == 0 {
			reads++
			f.write("a", "settled", 0o644)
		}
		return nil
	}
	if c, err := f.dir.Read("a", 100); err != nil || string(c.Bytes) != "settled" {
		t.Errorf("Read = %q, %v", c.Bytes, err)
	}
}

func all(projfs.Entry) bool { return true }

func paths(entries []projfs.Entry) []string {
	var out []string
	for _, e := range entries {
		out = append(out, fmt.Sprintf("%s:%v", e.Path, e.Kind))
	}
	slices.Sort(out)
	return out
}

func TestList(t *testing.T) {
	t.Parallel()
	f := setup(t)
	f.write("n/a", "12", 0o644)
	f.write("n/sub/b", "", 0o755)
	f.write("n/skip/c", "", 0o644)
	if err := os.Symlink("a", filepath.Join(f.root, "n/link")); err != nil {
		t.Fatal(err)
	}
	if err := unix.Mkfifo(filepath.Join(f.root, "n/pipe"), 0o600); err != nil {
		t.Fatal(err)
	}
	found, unreadable, err := f.dir.List("n", func(e projfs.Entry) bool { return e.Path != "n/skip" })
	if err != nil || len(unreadable) != 0 {
		t.Fatal(unreadable, err)
	}
	want := []string{"n/a:file", "n/link:symlink", "n/pipe:special file", "n/skip:folder", "n/sub/b:file", "n/sub:folder", "n:folder"}
	if got := paths(found); !slices.Equal(got, want) {
		t.Errorf("List = %q, want %q", got, want)
	}
	for _, e := range found {
		if (e.Path == "n/a" && e.Size != 2) || e.Exec != (e.Path == "n/sub/b") {
			t.Errorf("entry = %+v", e)
		}
	}
	if found, _, err := f.dir.List("n/a", all); err != nil || !slices.Equal(paths(found), []string{"n/a:file"}) {
		t.Errorf("List of a file = %+v, %v", found, err)
	}
	if _, _, err := f.dir.List("nope", all); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("List of nothing = %v", err)
	}
	if _, _, err := f.dir.List("n/a/x", all); !errors.Is(err, projfs.ErrNotFolder) {
		t.Errorf("List below a file = %v", err)
	}
	if _, _, err := f.dir.List("n/link/x", all); !errors.Is(err, projfs.ErrNotFolder) {
		t.Errorf("List below a symlink = %v", err)
	}
}

func TestListReportsUnreadable(t *testing.T) {
	t.Parallel()
	if os.Getuid() == 0 {
		t.Skip("root can read everything")
	}
	f := setup(t)
	f.write("n/a", "", 0o644)
	f.write("n/locked/b", "", 0o644)
	locked := filepath.Join(f.root, "n/locked")
	if err := os.Chmod(locked, 0); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(locked, 0o700) })
	found, unreadable, err := f.dir.List("n", all)
	if err != nil || !slices.Equal(unreadable, []string{"n/locked"}) || len(found) != 3 {
		t.Errorf("List = %+v, %q, %v", found, unreadable, err)
	}
	if _, unreadable, err := f.dir.List("n/locked/b", all); err != nil || !slices.Equal(unreadable, []string{"n/locked/b"}) {
		t.Errorf("List inside = %q, %v", unreadable, err)
	}
}

func TestStillThere(t *testing.T) {
	t.Parallel()
	root := filepath.Join(t.TempDir(), "p")
	if err := os.Mkdir(root, 0o755); err != nil {
		t.Fatal(err)
	}
	d := open(t, root, "")
	if err := d.StillThere(); err != nil {
		t.Error(err)
	}
	if _, ino := d.ID(); ino == 0 {
		t.Error("no identity")
	}
	if err := os.Rename(root, root+"2"); err != nil {
		t.Fatal(err)
	}
	if err := d.StillThere(); err == nil {
		t.Error("the folder is gone, but StillThere says nothing")
	}
	if err := os.Mkdir(root, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := d.StillThere(); err == nil {
		t.Error("another folder took its place, but StillThere says nothing")
	}
	if _, err := projfs.Open(filepath.Join(root, "nope"), ""); err == nil {
		t.Error("Open of a missing folder succeeded")
	}
}

func TestIsCheckout(t *testing.T) {
	t.Parallel()
	f := setup(t)
	f.write("repo/.git/HEAD", "", 0o644)
	f.write("tree/.git", "gitdir: x", 0o644)
	f.write("plain/a", "", 0o644)
	for rel, want := range map[string]bool{"repo": true, "tree": true, "plain": false} {
		if got, err := f.dir.IsCheckout(rel); err != nil || got != want {
			t.Errorf("IsCheckout(%s) = %v, %v", rel, got, err)
		}
	}
	if _, err := f.dir.IsCheckout("plain/a"); err == nil {
		t.Error("IsCheckout of a file succeeded")
	}
}

func TestSpelling(t *testing.T) {
	t.Parallel()
	f := setup(t)
	f.write("Notes/cafe\u0301/A.md", "", 0o644)
	spelled := map[string]string{"Notes": "Notes", "Notes/cafe\u0301/A.md": "Notes/cafe\u0301/A.md"}
	if runtime.GOOS == "darwin" {
		spelled["notes"] = "Notes"
		spelled["NOTES/caf\u00c9/a.md"] = "Notes/cafe\u0301/A.md"
	}
	for rel, want := range spelled {
		if got, err := f.dir.Spelling(rel); err != nil || got != want {
			t.Errorf("Spelling(%q) = %q, %v; want %q", rel, got, err, want)
		}
	}
	for _, rel := range []string{"missing", "Notes/missing", "missing/a", "Notes/cafe\u0301/A.md/x"} {
		if got, err := f.dir.Spelling(rel); !errors.Is(err, fs.ErrNotExist) {
			t.Errorf("Spelling(%q) = %q, %v; want ErrNotExist", rel, got, err)
		}
	}
}

func TestFold(t *testing.T) {
	t.Parallel()
	for _, same := range [][2]string{{"A.md", "a.md"}, {"caf\u00e9", "CAFE\u0301"}, {"σ", "ς"}, {"s", "ſ"}, {"ß", "ss"}} {
		if projfs.Fold(same[0]) != projfs.Fold(same[1]) {
			t.Errorf("Fold tells %q and %q apart", same[0], same[1])
		}
	}
	for _, differ := range [][2]string{{"a", "b"}, {"i", "İ"}, {"e", "é"}} {
		if projfs.Fold(differ[0]) == projfs.Fold(differ[1]) {
			t.Errorf("Fold takes %q and %q for one name", differ[0], differ[1])
		}
	}
	if runtime.GOOS != "darwin" {
		return
	}
	// The same questions, answered by the disk.
	for _, pair := range [][2]string{{"caf\u00e9", "CAFE\u0301"}, {"σ", "ς"}, {"s", "ſ"}, {"ß", "ss"}, {"i", "İ"}, {"e", "é"}} {
		dir := t.TempDir()
		if err := os.WriteFile(filepath.Join(dir, pair[0]), nil, 0o600); err != nil {
			t.Fatal(err)
		}
		_, err := os.Lstat(filepath.Join(dir, pair[1]))
		if (err == nil) != (projfs.Fold(pair[0]) == projfs.Fold(pair[1])) {
			t.Errorf("the disk and Fold disagree about %q and %q: %v", pair[0], pair[1], err)
		}
	}
}
