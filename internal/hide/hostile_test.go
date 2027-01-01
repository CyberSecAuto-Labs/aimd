package hide_test

import (
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"

	"github.com/CyberSecAuto-Labs/aimd/internal/hide"
	"github.com/CyberSecAuto-Labs/aimd/internal/testkit"
)

// atEdit runs f before each change to a shared file.
func (r *repo) tryWhile(rules hide.Rules, f func(n int)) (hide.Warnings, error) {
	r.t.Helper()
	d := r.open()
	defer func() { _ = d.Close() }()
	n := 0
	d.Step = func(name string) error {
		if name == "shared" {
			n++
			f(n)
		}
		return nil
	}
	return hide.Apply(d, rules) //nolint:wrapcheck // compared by tests
}

func wantVisible(t *testing.T, err error, paths ...string) {
	t.Helper()
	var visible *hide.VisibleError
	if !errors.As(err, &visible) || !slices.Equal(visible.Paths, paths) {
		t.Errorf("err = %v, want %q reported as visible", err, paths)
	}
}

func TestFailedApplyNeverExposesOldEntries(t *testing.T) {
	t.Parallel()
	r := newRepo(t)
	r.write("notes/a", word)
	r.apply(rulesFor("notes/a"))
	before := r.read(".git/info/exclude")
	r.write(".gitignore", "!/notes/\n")
	_, err := r.tryWhile(rulesFor("notes/"), func(int) {
		if got := testkit.WouldAdd(t, r.root); slices.Contains(got, "notes/a") {
			t.Errorf("git add -A stages %q", got)
		}
	})
	wantVisible(t, err, "notes")
	if got := r.read(".git/info/exclude"); got != before {
		t.Errorf("exclude = %q, want %q", got, before)
	}
}

func TestAbsorbedEntriesAreDropped(t *testing.T) {
	t.Parallel()
	r := newRepo(t)
	r.write("notes/a", word)
	r.apply(rulesFor("notes/a", "b"))
	_, err := r.tryWhile(rulesFor("notes/", "b"), func(int) {
		if got := testkit.WouldAdd(t, r.root); len(got) != 0 {
			t.Errorf("git add -A stages %q", got)
		}
	})
	if err != nil {
		t.Fatal(err)
	}
	if got := r.read(".git/info/exclude"); strings.Contains(got, "/notes/a") || !strings.Contains(got, "\n/notes\n") {
		t.Errorf("exclude = %q", got)
	}
}

func TestAbsentFolderIsCheckedAsAFolder(t *testing.T) {
	t.Parallel()
	r := newRepo(t)
	r.write(".gitignore", "!/notes/\n/notes/.*\n")
	_, err := r.try(rulesFor("notes/"))
	wantVisible(t, err, "notes")
}

func TestLeadingColon(t *testing.T) {
	t.Parallel()
	r := newRepo(t)
	r.write("foo", word)
	r.write(":foo", word)
	r.write(".gitignore", "!/:foo\n")
	_, err := r.try(rulesFor("foo", ":foo"))
	wantVisible(t, err, ":foo")
}

func TestPartialHidesWhatItCan(t *testing.T) {
	t.Parallel()
	r := newRepo(t)
	r.write("AGENTS.md", word)
	r.write("notes/a", word)
	r.write(".gitignore", "!AGENTS.md\n")
	rules := rulesFor("AGENTS.md", "notes/")
	rules.Partial = true
	_, err := r.try(rules)
	wantVisible(t, err, "AGENTS.md")
	if got := testkit.WouldAdd(t, r.root); !slices.Equal(got, []string{".gitignore", "AGENTS.md"}) {
		t.Errorf("git add -A stages %q", got)
	}
	if got := testkit.Search(t, r.root, word); !slices.Equal(got, []string{"AGENTS.md", "notes/a"}) {
		t.Errorf("search finds %q", got)
	}
}

func TestSearchFileCreatedMeanwhile(t *testing.T) {
	t.Parallel()
	r := newRepo(t)
	w, err := r.tryWhile(rulesFor("AGENTS.md"), func(n int) {
		if n == 1 {
			r.write(".ignore", "mine\n")
		}
	})
	if err != nil || len(w) != 1 {
		t.Errorf("Apply = %q, %v; want a warning", w, err)
	}
	if got := r.read(".ignore"); got != "mine\n" {
		t.Errorf(".ignore = %q", got)
	}
	if got := testkit.WouldAdd(t, r.root); !slices.Equal(got, []string{".ignore"}) {
		t.Errorf("the project's own .ignore must stay visible; git add -A stages %q", got)
	}
}

// The same, when aimd's own file was there before.
func TestSearchFileReplacedMeanwhile(t *testing.T) {
	t.Parallel()
	r := newRepo(t)
	r.apply(rulesFor("notes/"))
	rules := rulesFor("notes/")
	rules.Closed = []string{"notes/.env"}
	once := false
	w, err := r.tryWhile(rules, func(int) {
		if !once {
			once = true
			r.write(".ignore", "mine\n")
		}
	})
	if err != nil || len(w) != 1 {
		t.Errorf("Apply = %q, %v; want a warning", w, err)
	}
	if got := r.read(".ignore"); got != "mine\n" {
		t.Errorf(".ignore = %q", got)
	}
	if got := testkit.WouldAdd(t, r.root); !slices.Equal(got, []string{".ignore"}) {
		t.Errorf("the project's own .ignore must stay visible; git add -A stages %q", got)
	}
}

// aimd's .ignore names private files, so git must never see it.
func TestSearchFileIsHiddenFirst(t *testing.T) {
	t.Parallel()
	t.Run("the project's own one disappears", func(t *testing.T) {
		t.Parallel()
		r := newRepo(t)
		r.write(".ignore", "mine\n")
		d := r.open()
		defer func() { _ = d.Close() }()
		if err := hide.FromGit(d, rulesFor("notes/")); err != nil {
			t.Fatal(err)
		}
		if err := os.Remove(filepath.Join(r.root, ".ignore")); err != nil {
			t.Fatal(err)
		}
		if _, err := hide.Searchable(d, rulesFor("notes/")); err != nil {
			t.Fatal(err)
		}
		if got := testkit.WouldAdd(t, r.root); len(got) != 0 {
			t.Errorf("git add -A stages %q", got)
		}
	})
	t.Run("a rule cancels the hiding", func(t *testing.T) {
		t.Parallel()
		for _, before := range []bool{false, true} {
			r := newRepo(t)
			if before {
				r.apply(rulesFor("notes/"))
			}
			r.write(".gitignore", "!/.ignore\n")
			rules := rulesFor("notes/")
			rules.Partial = true
			if w := r.apply(rules); len(w) != 1 {
				t.Errorf("warnings = %q", w)
			}
			if got := testkit.WouldAdd(t, r.root); !slices.Equal(got, []string{".gitignore"}) {
				t.Errorf("git add -A stages %q", got)
			}
		}
	})
	t.Run("nothing is tracked any more", func(t *testing.T) {
		t.Parallel()
		r := newRepo(t)
		r.apply(rulesFor("notes/"))
		check := func(int) {
			if got := testkit.WouldAdd(t, r.root); len(got) != 0 {
				t.Errorf("git add -A stages %q", got)
			}
		}
		if _, err := r.tryWhile(rulesFor(), check); err != nil {
			t.Fatal(err)
		}
		if got := r.read(".git/info/exclude"); !r.missing(".ignore") || strings.Contains(got, "/.ignore") {
			t.Errorf("something is left; exclude = %q", got)
		}
	})
}

func TestTrackedPathRenamedInCaseOnly(t *testing.T) {
	t.Parallel()
	onlyMac(t)
	r := newRepo(t)
	rules := rulesFor("Été/", "Ärger.md")
	rules.Closed = []string{"Été/closed"}
	for _, name := range []string{"Été/a", "Été/closed", "Ärger.md"} {
		r.write(name, word)
	}
	r.apply(rules)
	for from, to := range map[string]string{"Été": "été", "Ärger.md": "ärger.md"} {
		if err := os.Rename(filepath.Join(r.root, from), filepath.Join(r.root, to)); err != nil {
			t.Fatal(err)
		}
	}
	r.apply(rules)
	if got := testkit.WouldAdd(t, r.root); len(got) != 0 {
		t.Errorf("git add -A stages %q", got)
	}
	if got := testkit.Search(t, r.root, word); len(got) != 2 {
		t.Errorf("search finds %q", got)
	}
}

func TestTrackedFolderBecameASymlink(t *testing.T) {
	t.Parallel()
	r := newRepo(t)
	r.write("notes/a", word)
	r.write("d/e/f", word)
	r.write("src/a", "public")
	r.apply(rulesFor("notes/", "d/e/"))
	for _, name := range []string{"notes", "d"} {
		if err := os.RemoveAll(filepath.Join(r.root, name)); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink("src", filepath.Join(r.root, name)); err != nil {
			t.Fatal(err)
		}
	}
	r.apply(rulesFor("notes/", "d/e/"))
	if got := testkit.WouldAdd(t, r.root); !slices.Equal(got, []string{"d", "src/a"}) {
		t.Errorf("git add -A stages %q", got)
	}
}

func TestSearchFileInProjectGit(t *testing.T) {
	t.Parallel()
	r := newRepo(t)
	r.apply(rulesFor("AGENTS.md"))
	testkit.Git(t, r.root, "add", "-f", ".ignore")
	before := r.read(".ignore")
	if w := r.apply(rulesFor("AGENTS.md", "private-name.md")); len(w) != 1 {
		t.Errorf("warnings = %q", w)
	}
	if got := r.read(".ignore"); got != before {
		t.Errorf(".ignore = %q; private names must not reach the project's git", got)
	}
}

func TestSearchFileIsASymlink(t *testing.T) {
	t.Parallel()
	r := newRepo(t)
	r.apply(rulesFor("AGENTS.md"))
	elsewhere := filepath.Join(t.TempDir(), "x")
	if err := os.Rename(filepath.Join(r.root, ".ignore"), elsewhere); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(elsewhere, filepath.Join(r.root, ".ignore")); err != nil {
		t.Fatal(err)
	}
	if w := r.apply(rulesFor("AGENTS.md", "b")); len(w) != 1 {
		t.Errorf("warnings = %q", w)
	}
	if b, err := os.ReadFile(elsewhere); err != nil || strings.Contains(string(b), "/b") {
		t.Errorf("the file behind the symlink = %q, %v", b, err)
	}
}

func TestSearchRulesAreExact(t *testing.T) {
	t.Parallel()
	r := newRepo(t)
	r.write(".gitignore", "/hidden/\n")
	for _, f := range []string{"hidden/secret\t", "hidden/secretX", "hidden/secret", "notes/s\u00a0", "notes/sX", "notes/s"} {
		r.write(f, word)
	}
	rules := rulesFor("hidden/secret\t", "notes/")
	rules.Closed = []string{"notes/s\u00a0"}
	r.apply(rules)
	want := []string{"hidden/secret\t", "notes/s", "notes/sX"}
	if got := testkit.Search(t, r.root, word); !slices.Equal(got, want) {
		t.Errorf("search finds %q, want %q", got, want)
	}
	plain := &repo{t: t, root: t.TempDir()}
	if _, err := plain.try(hide.Rules{Tracked: files(".d/two\nlines")}); err == nil {
		t.Error("a name that no rule can hold was accepted")
	}
}

func onlyMac(t *testing.T) {
	t.Helper()
	if runtime.GOOS != "darwin" {
		t.Skip("only macOS treats different spellings as one name")
	}
}

func TestClosedNameInAnotherSpelling(t *testing.T) {
	onlyMac(t)
	t.Parallel()
	r := newRepo(t)
	r.write("notes/cafe\u0301", word)
	rules := rulesFor("notes/")
	rules.Closed = []string{"notes/caf\u00e9"}
	r.apply(rules)
	if got := testkit.Search(t, r.root, word); len(got) != 0 {
		t.Errorf("search finds %q", got)
	}
}

func TestProjectGitInAnotherSpelling(t *testing.T) {
	onlyMac(t)
	t.Parallel()
	r := newRepo(t)
	r.write("AGENTS.md", "")
	r.write("Notes/A", "")
	testkit.Git(t, r.root, "add", "-A")
	got, err := hide.InProjectGit(r.root, files("agents.md", "notes/", "other"))
	if err != nil || !slices.Equal(got, []string{"AGENTS.md", "Notes/A"}) {
		t.Errorf("InProjectGit = %q, %v", got, err)
	}
}

// Each case is confirmed by really switching branches, which replaces the file.
func TestOtherBranchesThatWouldReplaceFiles(t *testing.T) {
	t.Parallel()
	type try struct{ there, tracked string }
	cases := []try{{"AGENTS.md", "AGENTS.md"}, {"notes", "notes/a"}, {"d/notes", "d/notes/deep/a"}}
	if runtime.GOOS == "darwin" {
		cases = append(cases, try{"AGENTS.md", "agents.md"}, try{"Docs/X/A", "docs/x/a"})
	}
	for _, c := range cases {
		r := newRepo(t)
		r.write("README", "")
		testkit.Git(t, r.root, "add", "-A")
		testkit.Git(t, r.root, "commit", "-qm", "1")
		testkit.Git(t, r.root, "switch", "-qc", "other")
		r.write(c.there, "theirs")
		testkit.Git(t, r.root, "add", "-A")
		testkit.Git(t, r.root, "commit", "-qm", "2")
		testkit.Git(t, r.root, "switch", "-q", "main")
		r.write(c.tracked, "private")
		r.apply(rulesFor(c.tracked))
		got, _, err := hide.OnOtherBranches(r.root, files(c.tracked, "unrelated", "d/other"))
		if err != nil || len(got) != 1 || !slices.Equal(got[c.tracked], []string{"other"}) {
			t.Errorf("%+v: OnOtherBranches = %q, %v", c, got, err)
		}
		testkit.Git(t, r.root, "switch", "-q", "other")
		if b, err := os.ReadFile(filepath.Join(r.root, c.tracked)); err == nil && string(b) == "private" {
			t.Errorf("%+v: this case is harmless", c)
		}
	}
}
