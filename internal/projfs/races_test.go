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

// An empty file is also an edit that may not be saved.
func TestLostNoteKeepsAnEmptyCopy(t *testing.T) {
	t.Parallel()
	f := setup(t)
	f.write("a", "current", 0o644)
	p := f.prove("a", "current")
	f.at("swap", func() error { f.write("a", "", 0o644); return nil })
	out, err := f.replace("a", "restored", p)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(filepath.Join(filepath.Dir(out.Where), "note.json")); err != nil {
		t.Fatal(err)
	}
	l := f.leftovers()
	if len(l) != 1 || !l[0].Swapped {
		t.Fatalf("leftovers = %+v", l)
	}
	if err := f.dir.Discard(l[0], history.Proof{}, f.store.Verify, replacedAt.Add(twoDays)); err == nil {
		t.Error("Discard deleted it")
	}
	if _, err := os.Lstat(out.Where); err != nil {
		t.Error(err)
	}
}

// Another program may close the file to others just then.
func TestEditSharedKeepsNewPermissions(t *testing.T) {
	t.Parallel()
	d, path, _ := shared(t)
	if err := d.EditShared(projfs.Exclude, addLine("1")); err != nil {
		t.Fatal(err)
	}
	atSwap(d, func() {
		if err := os.Chmod(path, 0o600); err != nil {
			t.Error(err)
		}
	})
	if err := d.EditShared(projfs.Exclude, addLine("2")); err != nil {
		t.Fatal(err)
	}
	if fi, err := os.Stat(path); err != nil || fi.Mode().Perm() != 0o600 {
		t.Errorf("mode = %v, %v", fi.Mode(), err)
	}
}

func TestSharedCopiesStayAWholeDay(t *testing.T) {
	t.Parallel()
	d, _, stage := shared(t)
	now := replacedAt.Add(900 * time.Millisecond)
	d.Now = func() time.Time { return now }
	for _, line := range []string{"1", "2"} {
		if err := d.EditShared(projfs.Exclude, addLine(line)); err != nil {
			t.Fatal(err)
		}
	}
	for _, c := range []struct {
		later time.Duration
		there bool
	}{{24*time.Hour - 500*time.Millisecond, true}, {2 * time.Second, false}} {
		now = now.Add(c.later)
		if err := d.EditShared(projfs.Exclude, addLine("2")); err != nil {
			t.Fatal(err)
		}
		if there := len(contents(t, stage)) > 0; there != c.there {
			t.Errorf("after %v more, the old copy is there: %v", c.later, there)
		}
	}
}

// Somebody may put a folder where the file was. It must stay in the project.
func TestReplaceLeavesANewFolder(t *testing.T) {
	t.Parallel()
	for _, when := range []string{"before the check", "after it"} {
		t.Run(when, func(t *testing.T) {
			t.Parallel()
			f := setup(t)
			f.write("a", "current", 0o644)
			p := f.prove("a", "current")
			appears := func() {
				if err := os.Remove(filepath.Join(f.root, "a")); err != nil {
					t.Error(err)
				}
				f.write("a/inner", "new", 0o644)
			}
			if when == "before the check" {
				f.at("swap", func() error { appears(); return nil })
			} else {
				f.dir.BeforeExchange(appears)
			}
			if _, err := f.replace("a", "restored", p); err == nil {
				t.Error("Replace replaced a folder")
			}
			if got := f.read("a/inner"); got != "new" {
				t.Errorf("a/inner = %q", got)
			}
			if l := f.leftovers(); len(l) != 0 {
				t.Errorf("leftovers = %+v", l)
			}
		})
	}
}

// A restore that was stopped right after the swap leaves the file private. What comes
// next gives it the permissions it had.
func TestPermissionsAfterAnInterruptedSwap(t *testing.T) {
	t.Parallel()
	for _, c := range []struct{ since, want os.FileMode }{{0o600, 0o640}, {0o400, 0o400}} {
		f := setup(t)
		f.write("a", "current", 0o640)
		p := f.prove("a", "current")
		stop := errors.New("stop")
		f.at("swapped", func() error { return stop })
		if _, err := f.replace("a", "restored", p); !errors.Is(err, stop) {
			t.Fatal(err)
		}
		if err := os.Chmod(filepath.Join(f.root, "a"), c.since); err != nil {
			t.Fatal(err)
		}
		if err := f.dir.Discard(f.leftovers()[0], p, f.store.Verify, replacedAt); !errors.Is(err, projfs.ErrTooSoon) {
			t.Fatal(err)
		}
		if got := f.mode("a").Perm(); got != c.want {
			t.Errorf("mode = %o, want %o", got, c.want)
		}
	}
}
