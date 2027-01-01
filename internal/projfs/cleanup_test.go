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

const day = 24 * time.Hour

// at runs f once, when the given step is reached.
func (f *fixture) at(step string, run func() error) {
	f.dir.Step = func(name string) error {
		if name == step && run != nil {
			now := run
			run = nil
			return now()
		}
		return nil
	}
}

// displaced replaces a file and returns the proof for what was there.
func (f *fixture) displaced(old string) history.Proof {
	f.t.Helper()
	f.write("a", old, 0o644)
	p := f.prove("a", old)
	if _, err := f.replace("a", "restored", p); err != nil {
		f.t.Fatal(err)
	}
	return p
}

// An editor that saves by renaming puts a new file where the copy just was.
func TestDiscardKeepsANewcomer(t *testing.T) {
	t.Parallel()
	for _, moment := range []string{"discard", "discarded"} {
		f := setup(t)
		p := f.displaced("old")
		l := f.leftovers()[0]
		f.at(moment, func() error {
			f.write("tmp", "newcomer", 0o644)
			return os.Rename(filepath.Join(f.root, "tmp"), l.Where)
		})
		if err := f.dir.Discard(l, p, f.store.Verify, replacedAt.Add(2*day)); !errors.Is(err, projfs.ErrKept) {
			t.Errorf("%s: Discard = %v, want ErrKept", moment, err)
		}
		left := f.leftovers()
		if len(left) != 1 || left[0].Content == nil || string(left[0].Content.Bytes) != "newcomer" || left[0].Note.Path != "a" {
			t.Errorf("%s: leftovers = %+v, want the newcomer with its note", moment, left)
		}
	}
}

// Another file beside the copy belongs to somebody else.
func TestDiscardKeepsOtherFiles(t *testing.T) {
	t.Parallel()
	f := setup(t)
	p := f.displaced("old")
	l := f.leftovers()[0]
	other := filepath.Join(filepath.Dir(l.Where), "content~")
	if err := os.WriteFile(other, []byte("precious"), 0o600); err != nil {
		t.Fatal(err)
	}
	for range 2 {
		if err := f.dir.Discard(l, p, f.store.Verify, replacedAt.Add(2*day)); !errors.Is(err, projfs.ErrKept) {
			t.Errorf("Discard = %v, want ErrKept", err)
		}
		if left := f.leftovers(); len(left) != 1 || left[0].Note.Path != "a" {
			t.Fatalf("leftovers = %+v", left)
		}
		l = f.leftovers()[0]
	}
	if b, err := os.ReadFile(other); err != nil || string(b) != "precious" {
		t.Errorf("the other file = %q, %v", b, err)
	}
}

// The staging folder of a plain project is an ordinary folder, where people can put
// things that only look like aimd's.
func TestLookalikesInTheStagingFolderStay(t *testing.T) {
	t.Parallel()
	for _, rel := range []string{
		"restore-manual/note.json",
		"restore-20260102-030405-0123456789ab/note.json",
		"restore-file",
	} {
		root := t.TempDir()
		mine := filepath.Join(root, projfs.PlainStaging, rel)
		if err := os.MkdirAll(filepath.Dir(mine), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(mine, []byte("my own"), 0o600); err != nil {
			t.Fatal(err)
		}
		d := open(t, root, "")
		left, err := d.Leftovers()
		if err != nil || len(left) != 1 || !left[0].Swapped {
			t.Fatalf("%s: leftovers = %+v, %v; want it reported", rel, left, err)
		}
		verify := func(history.Proof) error { return nil }
		if err := d.Discard(left[0], history.Proof{}, verify, time.Now().Add(100*day)); err == nil {
			t.Errorf("%s: Discard succeeded", rel)
		}
		if b, err := os.ReadFile(mine); err != nil || string(b) != "my own" {
			t.Errorf("%s = %q, %v", rel, b, err)
		}
	}
}

// The computer may sleep between preparing a file and swapping it.
func TestTheDayStartsAtTheSwap(t *testing.T) {
	t.Parallel()
	f := setup(t)
	now := replacedAt
	f.dir.Now = func() time.Time { return now }
	f.at("swap", func() error {
		now = now.Add(2 * day)
		return nil
	})
	p := f.displaced("old")
	l := f.leftovers()[0]
	if err := f.dir.Discard(l, p, f.store.Verify, now); !errors.Is(err, projfs.ErrTooSoon) {
		t.Errorf("right after the swap: %v, want ErrTooSoon", err)
	}
	if err := f.dir.Discard(l, p, f.store.Verify, now.Add(day)); err != nil {
		t.Errorf("a day later: %v", err)
	}
}

// Without a time of the swap, the day starts when the copy is first looked at.
func TestTheDayAfterAnInterruptedSwap(t *testing.T) {
	t.Parallel()
	f := setup(t)
	f.write("a", "old", 0o644)
	p := f.prove("a", "old")
	stop := errors.New("stop")
	f.at("swapped", func() error { return stop })
	if _, err := f.replace("a", "restored", p); !errors.Is(err, stop) {
		t.Fatal(err)
	}
	later := replacedAt.Add(5 * day)
	if err := f.dir.Discard(f.leftovers()[0], p, f.store.Verify, later); !errors.Is(err, projfs.ErrTooSoon) {
		t.Errorf("first look: %v, want ErrTooSoon", err)
	}
	if err := f.dir.Discard(f.leftovers()[0], p, f.store.Verify, later.Add(day)); err != nil {
		t.Errorf("a day after the first look: %v", err)
	}
	if l := f.leftovers(); len(l) != 0 {
		t.Errorf("leftovers = %+v", l)
	}
}

// Stopped while deleting, the copy is still there with what was written to it last.
func TestInterruptedDiscard(t *testing.T) {
	t.Parallel()
	stop := errors.New("stop")
	for _, late := range []string{"", " late"} {
		f := setup(t)
		f.write("a", "old", 0o644)
		p := f.prove("a", "old")
		h := f.openForAppend("a")
		if _, err := f.replace("a", "restored", p); err != nil {
			t.Fatal(err)
		}
		f.at("discarded", func() error {
			if _, err := h.WriteString(late); err != nil {
				t.Error(err)
			}
			return stop
		})
		if err := f.dir.Discard(f.leftovers()[0], p, f.store.Verify, replacedAt.Add(2*day)); !errors.Is(err, stop) {
			t.Fatal(err)
		}
		l := f.leftovers()
		if len(l) != 1 || !l[0].Swapped || l[0].Content == nil || string(l[0].Content.Bytes) != "old"+late {
			t.Fatalf("leftovers = %+v, want %q", l, "old"+late)
		}
		if b, err := os.ReadFile(l[0].Where); err != nil || string(b) != "old"+late {
			t.Errorf("Where = %q: %q, %v", l[0].Where, b, err)
		}
		if err := f.dir.Discard(l[0], f.prove("a", "old"+late), f.store.Verify, replacedAt.Add(2*day)); err != nil {
			t.Errorf("the second try: %v", err)
		}
		if l := f.leftovers(); len(l) != 0 {
			t.Errorf("leftovers = %+v", l)
		}
	}
}

func TestInterruptedDiscardAndANewcomer(t *testing.T) {
	t.Parallel()
	f := setup(t)
	p := f.displaced("old")
	stop := errors.New("stop")
	f.at("discarded", func() error { return stop })
	l := f.leftovers()[0]
	if err := f.dir.Discard(l, p, f.store.Verify, replacedAt.Add(2*day)); !errors.Is(err, stop) {
		t.Fatal(err)
	}
	if err := os.WriteFile(l.Where, []byte("newcomer"), 0o600); err != nil {
		t.Fatal(err)
	}
	left := f.leftovers()
	if len(left) != 1 || !left[0].Swapped || left[0].Content != nil {
		t.Fatalf("leftovers = %+v, want one that needs a look", left)
	}
	if err := f.dir.Discard(left[0], p, f.store.Verify, replacedAt.Add(9*day)); err == nil {
		t.Error("Discard chose one of two files")
	}
	if b, err := os.ReadFile(l.Where); err != nil || string(b) != "newcomer" {
		t.Errorf("the newcomer = %q, %v", b, err)
	}
}

// A plain folder that became a repository keeps its copies where git never looks.
func TestAdoptPlain(t *testing.T) {
	t.Parallel()
	f := setup(t)
	plain := open(t, f.root, "")
	plain.Now = f.dir.Now
	f.write("a", "old", 0o644)
	p := f.prove("a", "old")
	note := projfs.Note{Key: key, Path: "a", At: replacedAt}
	if _, err := plain.Replace("a", projfs.Content{Bytes: []byte("restored")}, p, f.store.Verify, note); err != nil {
		t.Fatal(err)
	}
	stop := errors.New("stop")
	f.at("adopt", func() error { return stop })
	if err := f.dir.AdoptPlain(); !errors.Is(err, stop) {
		t.Fatalf("AdoptPlain = %v", err)
	}
	for range 2 { // the second time, there is nothing to do
		if err := f.dir.AdoptPlain(); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := os.Lstat(filepath.Join(f.root, projfs.PlainStaging)); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("the old staging folder is still there: %v", err)
	}
	l := f.leftovers()
	if len(l) != 1 || !l[0].Swapped || l[0].Note.Path != "a" || string(l[0].Content.Bytes) != "old" {
		t.Errorf("leftovers = %+v", l)
	}
}
