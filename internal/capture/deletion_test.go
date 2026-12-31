package capture_test

import (
	"maps"
	"slices"
	"testing"

	"github.com/CyberSecAuto-Labs/aimd/internal/capture"
)

func TestMissingAndEmptyTrackedFolderAsk(t *testing.T) {
	t.Parallel()
	for name, gone := range map[string]func(p *project){
		"missing": func(p *project) { p.remove("n") },
		"empty":   func(p *project) { p.remove("n/a") },
		"only finder's file": func(p *project) {
			p.remove("n/a")
			p.write("n/.DS_Store")
		},
		"only an empty folder": func(p *project) {
			p.remove("n/a")
			p.write("n/sub/x")
			p.remove("n/sub/x")
		},
		// Its content is saved elsewhere, but this may still be an unmounted drive.
		"moved away": func(p *project) { p.move("n/a", "m/a") },
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			p := newProject(t, "n/", "m/")
			p.write("n/a", "m/b")
			p.save(nil)
			gone(p)
			before := maps.Clone(p.last)
			ask := &answers{}
			r := p.save(ask)
			wantAsked(t, ask, "deletions n/a")
			wantReasons(t, "Held", r.Held, reasons{"n/a": capture.Deleted})
			wantDeleted(t, r)
			for path, saved := range before {
				if r.Files[path] != saved {
					t.Errorf("the saved copy of %s became %+v, want %+v", path, r.Files[path], saved)
				}
			}
			r = p.save(&answers{deletions: yes()})
			if !slices.Equal(r.Deleted, []string{"n/a"}) || len(r.Held) != 0 {
				t.Errorf("after yes: %+v", r)
			}
			ask = &answers{}
			p.save(ask)
			wantAsked(t, ask) // an empty folder with nothing saved is fine
		})
	}
}

func TestOneAndTwoDeletions(t *testing.T) {
	t.Parallel()
	p := newProject(t, "n/", "f")
	p.write("n/a", "n/b", "n/c", "n/d", "f")
	p.save(nil)
	p.remove("f")
	ask := &answers{}
	r := p.save(ask)
	wantAsked(t, ask)
	if !slices.Equal(r.Deleted, []string{"f"}) {
		t.Errorf("deleted = %q", r.Deleted)
	}

	p.remove("n/a", "n/b")
	for _, answer := range []*bool{nil, no()} {
		ask := &answers{deletions: answer}
		r := p.save(ask)
		wantAsked(t, ask, "deletions n/a n/b")
		wantReasons(t, "Held", r.Held, reasons{"n/a": capture.Deleted, "n/b": capture.Deleted})
		p.want(r.Files, "n/a", "n/b", "n/c", "n/d")
	}
	r = p.save(&answers{deletions: yes()})
	if !slices.Equal(r.Deleted, []string{"n/a", "n/b"}) {
		t.Errorf("deleted = %q", r.Deleted)
	}
	p.want(r.Files, "n/c", "n/d")
}

func TestMovesDoNotAsk(t *testing.T) {
	t.Parallel()
	p := newProject(t, "from/", "to/")
	p.write("from/1", "from/2", "from/3", "from/4", "from/5", "from/stays", "from/6", "from/7", "to/x")
	p.save(nil)
	for _, f := range []string{"1", "2", "3", "4", "5"} {
		p.move("from/"+f, "to/"+f)
	}
	ask := &answers{}
	r := p.save(ask)
	wantAsked(t, ask)
	if len(r.Deleted) != 5 || len(r.New) != 5 {
		t.Errorf("result = %+v", r)
	}
	for _, f := range []string{"6", "7"} {
		p.move("from/"+f, "to/"+f)
		p.write("to/" + f + "=edited")
	}
	p.save(ask)
	wantAsked(t, ask, "deletions from/6 from/7")
}

func TestDeletedCopiesAreNotMoves(t *testing.T) {
	t.Parallel()
	p := newProject(t, "n/")
	p.write("n/a=same", "n/b=same", "n/c=same")
	p.save(nil)
	p.remove("n/a", "n/b")
	ask := &answers{}
	p.save(ask)
	wantAsked(t, ask, "deletions n/a n/b")
	// One new copy explains one of them, not both.
	p.write("n/d=same")
	ask = &answers{}
	r := p.save(ask)
	wantAsked(t, ask)
	if len(r.Deleted) != 2 {
		t.Errorf("deleted = %q", r.Deleted)
	}
}
