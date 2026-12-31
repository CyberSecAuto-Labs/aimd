package capture_test

import (
	"os"
	"runtime"
	"slices"
	"testing"

	"github.com/CyberSecAuto-Labs/aimd/internal/capture"
	"github.com/CyberSecAuto-Labs/aimd/internal/testkit"
)

func onlyMac(t *testing.T) {
	t.Helper()
	if runtime.GOOS != "darwin" {
		t.Skip("only macOS treats different spellings as one name")
	}
}

func (p *project) chmod(rel string, mode os.FileMode) {
	p.t.Helper()
	if err := os.Chmod(p.path(rel), mode); err != nil {
		p.t.Fatal(err)
	}
	p.t.Cleanup(func() { _ = os.Chmod(p.path(rel), 0o700) })
}

func wantDeleted(t *testing.T, r capture.Result, want ...string) {
	t.Helper()
	if !slices.Equal(r.Deleted, want) {
		t.Errorf("deleted = %q, want %q", r.Deleted, want)
	}
}

func TestAnswerForgottenWhileDeletionIsOpen(t *testing.T) {
	t.Parallel()
	p := newProject(t, "n/")
	p.write("n/.env=old")
	p.save(&answers{secret: map[string]bool{"n/.env": true}})
	p.remove("n/.env")
	p.save(nil) // the empty folder asks, nobody answers
	p.write("n/.env=new secret")
	ask := &answers{}
	r := p.save(ask)
	wantAsked(t, ask, "secret n/.env")
	p.want(r.Files, "n/.env=old")
}

func TestRespelledFilesThatAreNotSaved(t *testing.T) {
	onlyMac(t)
	t.Parallel()
	p := newProject(t, "n/")
	p.write("n/a", "n/b", "n/c")
	p.save(nil)
	for _, f := range []string{"a", "b"} {
		p.move("n/"+f, "n/"+map[string]string{"a": "A", "b": "B"}[f])
	}
	p.write("n/A="+block("", "1"), "n/B="+block("", "2"))
	r := p.save(&answers{secret: map[string]bool{"n/B": false}})
	wantReasons(t, "Held", r.Held, reasons{"n/A": capture.LikelySecret})
	wantReasons(t, "Skipped", r.Skipped, reasons{"n/B": capture.Refused})
	p.want(r.Files, "n/a", "n/b", "n/c")
	wantDeleted(t, r)
}

func TestRespelledFolderThatIsNotRead(t *testing.T) {
	onlyMac(t)
	t.Parallel()
	for name, c := range map[string]struct {
		change func(p *project)
		held   reasons
		skip   reasons
	}{
		"unreadable": {
			change: func(p *project) { p.chmod("n/X", 0) },
			held:   reasons{"n/X": capture.Unreadable},
		},
		"checkout": {
			change: func(p *project) {
				testkit.Git(t, p.root, "init", "-q", "n/X")
				p.remove("n/X/a")
			},
			skip: reasons{"n/X": capture.NestedRepo},
		},
	} {
		p := newProject(t, "n/")
		p.write("n/x/a", "n/stays")
		p.save(nil)
		p.move("n/x", "n/X")
		c.change(p)
		r := p.save(nil)
		wantReasons(t, name+": Held", r.Held, c.held)
		wantReasons(t, name+": Skipped", r.Skipped, c.skip)
		p.want(r.Files, "n/x/a", "n/stays")
		wantDeleted(t, r)
	}
}

func TestKindChangeInAnotherSpelling(t *testing.T) {
	onlyMac(t)
	t.Parallel()
	p := newProject(t, "n/")
	p.write("n/x", "n/d/y", "n/stays")
	p.save(nil)
	p.remove("n/x", "n/d")
	p.write("n/X/inside", "n/D")
	r := p.save(nil)
	wantReasons(t, "Held", r.Held, reasons{"n/X": capture.KindChanged, "n/D": capture.KindChanged})
	p.want(r.Files, "n/x", "n/d/y", "n/stays")
	wantDeleted(t, r)
}

func TestOneRenameExcusesOneFile(t *testing.T) {
	onlyMac(t)
	t.Parallel()
	p := newProject(t, "n/")
	p.write("n/a=same", "n/b=same", "n/c", "n/d")
	p.save(nil)
	p.move("n/a", "n/A")
	p.remove("n/b", "n/c")
	ask := &answers{}
	p.save(ask)
	wantAsked(t, ask, "deletions n/b n/c")
}

func TestFolderBecomesCheckoutDuringScan(t *testing.T) {
	t.Parallel()
	p := newProject(t, "n/")
	p.write("n/x/a", "n/stays")
	p.save(nil)
	p.remove("n/x/a")
	once := false
	p.step = func(string) error {
		if !once {
			once = true
			testkit.Git(t, p.root, "init", "-q", "n/x")
			p.write("n/x/a")
		}
		return nil
	}
	r := p.save(nil)
	wantReasons(t, "Skipped", r.Skipped, reasons{"n/x": capture.NestedRepo})
	p.want(r.Files, "n/x/a", "n/stays")
}

func TestFileThatHidesFromEveryListing(t *testing.T) {
	t.Parallel()
	p := newProject(t, "a/", "b/")
	p.write("a/1", "b/2", "b/f")
	p.save(nil)
	p.step = func(name string) error {
		if name == "listed a" {
			p.move("b/f", "a/f")
		} else {
			p.move("a/f", "b/f")
		}
		return nil
	}
	r := p.save(nil)
	wantDeleted(t, r)
	p.want(r.Files, "a/1", "b/2", "b/f")
	wantReasons(t, "Held", r.Held, reasons{"b/f": capture.Changing})
}

func TestSecretOfAnAbandonedTry(t *testing.T) {
	t.Parallel()
	p := newProject(t, "m/", "n/")
	p.write("m/a", "n/a")
	p.save(nil)
	p.write("n/.env=temporary")
	n := 0
	p.step = func(string) error {
		if n++; n == 3 { // the first try has read everything and looks again
			p.remove("n/.env")
		}
		return nil
	}
	ask := &answers{secret: map[string]bool{"n/.env": true}}
	r := p.save(ask)
	wantAsked(t, ask)
	if len(r.Answers) != 0 || slices.Contains(p.written, "temporary") {
		t.Errorf("answers = %v, written = %q", r.Answers, p.written)
	}
}

func TestCheckoutAboveATrackedPath(t *testing.T) {
	t.Parallel()
	p := newProject(t, "d/f", "d/n/", "e")
	p.write("d/f", "d/n/a", "d/n/b", "e")
	p.save(nil)
	testkit.Git(t, p.root, "init", "-q", "d")
	p.write("d/f=2", "d/n/new", "e=2")
	p.remove("d/n/a", "d/n/b")
	ask := &answers{}
	r := p.save(ask)
	wantAsked(t, ask)
	wantReasons(t, "Skipped", r.Skipped, reasons{"d": capture.NestedRepo})
	p.want(r.Files, "d/f", "d/n/a", "d/n/b", "e=2")
}

func TestNamesTheDiskTellsApart(t *testing.T) {
	onlyMac(t)
	t.Parallel()
	p := newProject(t, "n/")
	p.write("n/i", "n/i2", "n/stays")
	p.save(nil)
	p.write("n/İ=x", "n/İ2=y")
	p.remove("n/i", "n/i2")
	ask := &answers{}
	p.save(ask)
	wantAsked(t, ask, "deletions n/i n/i2")
}

func TestSavedNamesTheDiskCannotTellApart(t *testing.T) {
	onlyMac(t)
	t.Parallel()
	for _, pair := range [][2]string{{"n/σ", "n/ς"}, {"n/s", "n/ſ"}, {"n/ß", "n/ss"}} {
		p := newProject(t, "n/")
		p.write(pair[0], "n/other")
		p.save(nil)
		p.last[pair[1]] = p.last["n/other"] // saved elsewhere
		r := p.save(nil)
		wantReasons(t, "Skipped", r.Skipped, reasons{pair[0]: capture.BadName, pair[1]: capture.BadName})
		wantDeleted(t, r)
	}
}

func TestExceptionsKeepTheirCopies(t *testing.T) {
	t.Parallel()
	p := newProject(t, "n/")
	p.write("n/except/a", "n/except/b", "n/stays")
	p.save(nil)
	p.info.Except = []string{"n/except"}
	p.write("n/except/a=edited")
	p.remove("n/except/b")
	r := p.save(nil)
	p.want(r.Files, "n/except/a", "n/except/b", "n/stays")
	wantDeleted(t, r)
	if runtime.GOOS != "darwin" {
		return
	}
	p.move("n/except", "n/Except")
	r = p.save(nil)
	p.want(r.Files, "n/except/a", "n/except/b", "n/stays")
	if len(r.New)+len(r.Changed)+len(r.Deleted) != 0 || slices.Contains(p.written, "edited") {
		t.Errorf("result = %+v", r)
	}
}

func TestMoveThatAlsoChangesTheMode(t *testing.T) {
	t.Parallel()
	p := newProject(t, "n/")
	p.write("n/a", "n/b", "n/stays")
	p.save(nil)
	p.move("n/a", "n/new")
	p.chmod("n/new", 0o700)
	p.remove("n/b")
	ask := &answers{}
	p.save(ask)
	wantAsked(t, ask, "deletions n/a n/b")
}
