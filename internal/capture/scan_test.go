package capture_test

import (
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"testing"

	"golang.org/x/sys/unix"

	"github.com/CyberSecAuto-Labs/aimd/internal/capture"
	"github.com/CyberSecAuto-Labs/aimd/internal/history"
	"github.com/CyberSecAuto-Labs/aimd/internal/projfs"
	"github.com/CyberSecAuto-Labs/aimd/internal/testkit"
)

func TestScan(t *testing.T) {
	t.Parallel()
	p := newProject(t, "AGENTS.md", "notes/")
	p.write("AGENTS.md", "notes/a", "notes/d/b=", "other")
	r := p.save(nil)
	p.want(r.Files, "AGENTS.md", "notes/a", "notes/d/b=")
	if !slices.Equal(r.New, []string{"AGENTS.md", "notes/a", "notes/d/b"}) || len(r.Changed)+len(r.Deleted) != 0 {
		t.Errorf("result = %+v", r)
	}
	p.write("AGENTS.md=2", "notes/new")
	if err := os.Chmod(p.path("notes/a"), 0o700); err != nil {
		t.Fatal(err)
	}
	p.remove("notes/d")
	r = p.save(nil)
	p.want(r.Files, "AGENTS.md=2", "notes/a", "notes/new")
	if !slices.Equal(r.New, []string{"notes/new"}) || !slices.Equal(r.Changed, []string{"AGENTS.md", "notes/a"}) || !slices.Equal(r.Deleted, []string{"notes/d/b"}) {
		t.Errorf("result = %+v", r)
	}
	if !r.Files["notes/a"].Exec || r.Files["AGENTS.md"].Exec {
		t.Error("the executable bit is not saved")
	}
	wantReasons(t, "Held", r.Held, nil)
	wantReasons(t, "Skipped", r.Skipped, nil)
	if r = p.save(nil); len(r.New)+len(r.Changed)+len(r.Deleted) != 0 {
		t.Errorf("nothing changed, but result = %+v", r)
	}
}

func TestSkippedItems(t *testing.T) {
	t.Parallel()
	p := newProject(t, "n/")
	p.write("n/a", "n/.DS_Store", "n/.svn/x", "n/.hg/x", "n/sub/.jj/x", "n/out/x", "n/out/deep/y", "n/outer", "n/link", "n/link2/x")
	p.save(nil)
	p.info.Except = []string{"n/out"}
	p.remove("n/link", "n/link2")
	for _, l := range []string{"n/link", "n/link2"} {
		if err := os.Symlink("a", p.path(l)); err != nil {
			t.Fatal(err)
		}
	}
	if err := unix.Mkfifo(p.path("n/pipe"), 0o600); err != nil {
		t.Fatal(err)
	}
	ask := &answers{}
	r := p.save(ask)
	wantAsked(t, ask)
	wantReasons(t, "Skipped", r.Skipped, reasons{"n/link": capture.Link, "n/link2": capture.Link, "n/pipe": capture.Special})
	p.want(r.Files, "n/a", "n/outer", "n/link", "n/link2/x", "n/out/x", "n/out/deep/y")
	if len(r.Deleted) != 0 {
		t.Errorf("deleted = %q", r.Deleted)
	}
}

func TestMoveDuringScanIsNotADeletion(t *testing.T) {
	t.Parallel()
	p := newProject(t, "to/", "from/")
	p.write("to/x", "from/f", "from/y")
	p.save(nil)
	moved := false
	p.step = func(name string) error {
		if name == "listed to" && !moved {
			moved = true
			p.move("from/f", "to/f")
		}
		return nil
	}
	r := p.save(nil)
	p.want(r.Files, "to/x", "to/f=content of from/f", "from/y")
}

func TestEndlessChangesRecordNoDeletions(t *testing.T) {
	t.Parallel()
	p := newProject(t, "n/")
	p.write("n/a", "n/b")
	p.save(nil)
	p.remove("n/b")
	n := 0
	p.step = func(name string) error {
		if name == "listed n" {
			n++
			p.write("n/new" + strconv.Itoa(n))
		}
		return nil
	}
	r := p.save(nil)
	if len(r.Deleted) != 0 {
		t.Errorf("deleted = %q", r.Deleted)
	}
	wantReasons(t, "Held", r.Held, reasons{"n/b": capture.Changing})
	if _, ok := r.Files["n/b"]; !ok {
		t.Error("the saved copy of n/b is gone")
	}
	if n > 10 {
		t.Errorf("listed %d times", n)
	}
	p.step = nil
	if r = p.save(nil); !slices.Equal(r.Deleted, []string{"n/b"}) {
		t.Errorf("once it is quiet, deleted = %q", r.Deleted)
	}
}

func TestChangingFileIsHeld(t *testing.T) {
	t.Parallel()
	p := newProject(t, "n/")
	p.write("n/a=1", "n/b")
	p.save(nil)
	d, err := projfs.Open(p.root, "")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = d.Close() }()
	size := 1
	d.Step = func(name string) error {
		if name == "read" {
			size++
			p.write("n/a=" + strings.Repeat("x", size))
		}
		return nil
	}
	r, err := capture.Scan(capture.Input{Dir: d, Info: p.info, Last: p.last, Write: func(b []byte) (history.BlobID, error) { return blobID(b), nil }})
	if err != nil {
		t.Fatal(err)
	}
	wantReasons(t, "Held", r.Held, reasons{"n/a": capture.Changing})
	p.want(r.Files, "n/a=1", "n/b")
}

func TestUnreadableFolderKeepsFiles(t *testing.T) {
	t.Parallel()
	if os.Getuid() == 0 {
		t.Skip("root can read everything")
	}
	p := newProject(t, "n/", "m/", "f")
	p.write("n/a", "n/locked/b", "n/locked/d/c", "n/file", "m/x", "f")
	p.save(nil)
	for _, rel := range []string{"n/locked", "n/file", "m", "f"} {
		if err := os.Chmod(p.path(rel), 0); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = os.Chmod(p.path(rel), 0o700) })
	}
	ask := &answers{}
	r := p.save(ask)
	wantAsked(t, ask)
	wantReasons(t, "Held", r.Held, reasons{"n/locked": capture.Unreadable, "n/file": capture.Unreadable, "m": capture.Unreadable, "f": capture.Unreadable})
	p.want(r.Files, "n/a", "n/locked/b", "n/locked/d/c", "n/file", "m/x", "f")
}

func TestNestedRepoSkippedOnce(t *testing.T) {
	t.Parallel()
	p := newProject(t, "n/")
	p.write("n/a", "n/was/file")
	p.save(nil)
	outer := t.TempDir()
	testkit.Git(t, outer, "init", "-q")
	testkit.Git(t, outer, "commit", "-q", "--allow-empty", "-m", "x")
	testkit.Git(t, outer, "worktree", "add", "-q", p.path("n/tree"))
	testkit.Git(t, p.root, "init", "-q", "n/was")
	p.write("n/tree/x", "n/tree/deep/y", "n/was/new")
	r := p.save(nil)
	wantReasons(t, "Skipped", r.Skipped, reasons{"n/tree": capture.NestedRepo, "n/was": capture.NestedRepo})
	p.want(r.Files, "n/a", "n/was/file")
}

func TestKindChangeHoldsSubtree(t *testing.T) {
	t.Parallel()
	p := newProject(t, "n/", "file", "dir/")
	p.write("n/f", "n/d/x", "n/d/y", "n/ok", "file", "dir/x")
	p.save(nil)
	p.remove("n/f", "n/d", "file", "dir")
	p.write("n/f/inside", "n/f/deep/er", "n/d", "file/inside", "dir", "n/ok=2")
	ask := &answers{}
	r := p.save(ask)
	wantAsked(t, ask)
	wantReasons(t, "Held", r.Held, reasons{"n/f": capture.KindChanged, "n/d": capture.KindChanged, "file": capture.KindChanged, "dir": capture.KindChanged})
	p.want(r.Files, "n/f", "n/d/x", "n/d/y", "n/ok=2", "file", "dir/x")
}

func TestParentReplacedBySymlink(t *testing.T) {
	t.Parallel()
	p := newProject(t, "d/f", "d/g/")
	p.write("d/f", "d/g/x")
	p.save(nil)
	p.move("d", "elsewhere")
	if err := os.Symlink("elsewhere", p.path("d")); err != nil {
		t.Fatal(err)
	}
	r := p.save(nil)
	wantReasons(t, "Held", r.Held, reasons{"d/f": capture.KindChanged, "d/g": capture.KindChanged})
	p.want(r.Files, "d/f", "d/g/x")
}

func TestNamesThatCollide(t *testing.T) {
	t.Parallel()
	composed, apart := "n/caf\u00e9.md", "n/cafe\u0301.md"
	p := newProject(t, "n/")
	p.write("n/A.md", "n/b", composed)
	p.save(nil)
	a := p.last["n/A.md"]
	if runtime.GOOS == "darwin" {
		// Saved elsewhere: this disk can only hold one of each pair.
		p.last["n/a.md"], p.last[apart] = a, a
	} else {
		p.write("n/a.md", apart)
	}
	r := p.save(nil)
	wantReasons(t, "Skipped", r.Skipped, reasons{"n/A.md": capture.BadName, "n/a.md": capture.BadName, composed: capture.BadName, apart: capture.BadName})
	if len(r.Deleted)+len(r.New)+len(r.Changed) != 0 {
		t.Errorf("result = %+v", r)
	}
	if _, ok := r.Files["n/A.md"]; !ok {
		t.Error("the saved copy is gone")
	}
}

func TestCaseRename(t *testing.T) {
	t.Parallel()
	if runtime.GOOS != "darwin" {
		t.Skip("on Linux these are different files")
	}
	p := newProject(t, "n/")
	p.write("n/a.md", "n/b.md", "n/c.md")
	p.save(nil)
	for _, f := range []string{"n/a.md", "n/b.md"} {
		p.move(f, strings.ToUpper(f[:3])+f[3:])
		p.write(strings.ToUpper(f[:3]) + f[3:] + "=edited too")
	}
	ask := &answers{}
	r := p.save(ask)
	wantAsked(t, ask) // the files are still there, under another spelling
	var got []string
	for f := range r.Files {
		got = append(got, filepath.Base(f))
	}
	slices.Sort(got)
	if !slices.Equal(got, []string{"A.md", "B.md", "c.md"}) {
		t.Errorf("files = %q", got)
	}
}

func TestNamesGitCannotStore(t *testing.T) {
	t.Parallel()
	p := newProject(t, "n/")
	p.write("n/git~1", "n/a")
	r := p.save(nil)
	wantReasons(t, "Skipped", r.Skipped, reasons{"n/git~1": capture.BadName})
	p.want(r.Files, "n/a")
}

func TestSizeLimit(t *testing.T) {
	t.Parallel()
	p := newProject(t, "n/")
	p.write("n/max", "n/over=small")
	p.save(nil)
	if err := os.Truncate(p.path("n/max"), 50<<20); err != nil {
		t.Fatal(err)
	}
	if err := os.Truncate(p.path("n/over"), 50<<20+1); err != nil {
		t.Fatal(err)
	}
	r := p.save(nil)
	wantReasons(t, "Skipped", r.Skipped, reasons{"n/over": capture.TooBig})
	if got := p.blobs[r.Files["n/max"].Blob]; len(got) != 50<<20 {
		t.Errorf("n/max was saved with %d bytes", len(got))
	}
	if got := p.blobs[r.Files["n/over"].Blob]; got != "small" {
		t.Errorf("the saved copy of n/over is gone")
	}
}

func TestStepAndWriteErrorsStopTheScan(t *testing.T) {
	t.Parallel()
	p := newProject(t, "n/")
	p.write("n/a")
	d, err := projfs.Open(p.root, "")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = d.Close() }()
	fail := func([]byte) (history.BlobID, error) { return "", errStop }
	if _, err := capture.Scan(capture.Input{Dir: d, Info: p.info, Write: fail}); !errors.Is(err, errStop) {
		t.Errorf("err = %v", err)
	}
	stop := func(string) error { return errStop }
	if _, err := capture.Scan(capture.Input{Dir: d, Info: p.info, Write: fail, Step: stop}); !errors.Is(err, errStop) {
		t.Errorf("err = %v", err)
	}
}
