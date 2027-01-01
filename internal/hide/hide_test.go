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
	"github.com/CyberSecAuto-Labs/aimd/internal/history"
	"github.com/CyberSecAuto-Labs/aimd/internal/projfs"
	"github.com/CyberSecAuto-Labs/aimd/internal/testkit"
)

func TestMain(m *testing.M) { testkit.Main(m) }

const word = "needle"

type repo struct {
	t       *testing.T
	root    string
	exclude string
}

func newRepo(t *testing.T) *repo {
	t.Helper()
	root := t.TempDir()
	testkit.Git(t, root, "init", "-q", "-b", "main")
	return &repo{t: t, root: root, exclude: filepath.Join(root, ".git", "info", "exclude")}
}

func (r *repo) write(rel, content string) {
	r.t.Helper()
	p := filepath.Join(r.root, rel)
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		r.t.Fatal(err)
	}
	if err := os.WriteFile(p, []byte(content), 0o600); err != nil {
		r.t.Fatal(err)
	}
}

func (r *repo) read(rel string) string {
	r.t.Helper()
	b, err := os.ReadFile(filepath.Join(r.root, rel))
	if err != nil {
		r.t.Fatal(err)
	}
	return string(b)
}

func (r *repo) missing(rel string) bool {
	_, err := os.Lstat(filepath.Join(r.root, rel))
	return errors.Is(err, os.ErrNotExist)
}

// open opens the project as a newly started aimd would.
func (r *repo) open() *projfs.Dir {
	r.t.Helper()
	git := ""
	if r.exclude != "" {
		git = filepath.Dir(filepath.Dir(r.exclude))
	}
	d, err := projfs.Open(r.root, git)
	if err != nil {
		r.t.Fatal(err)
	}
	r.t.Cleanup(func() { _ = d.Close() })
	return d
}

func (r *repo) try(rules hide.Rules) (hide.Warnings, error) {
	r.t.Helper()
	d := r.open()
	defer func() { _ = d.Close() }()
	return hide.Apply(d, rules) //nolint:wrapcheck // compared by tests
}

func (r *repo) remove() error {
	r.t.Helper()
	d := r.open()
	defer func() { _ = d.Close() }()
	return hide.Remove(d) //nolint:wrapcheck // compared by tests
}

func (r *repo) apply(rules hide.Rules) hide.Warnings {
	r.t.Helper()
	w, err := r.try(rules)
	if err != nil {
		r.t.Fatalf("Apply: %v", err)
	}
	return w
}

func files(paths ...string) []history.Tracked {
	var out []history.Tracked
	for _, p := range paths {
		out = append(out, history.Tracked{Path: strings.TrimSuffix(p, "/"), Dir: strings.HasSuffix(p, "/")})
	}
	return out
}

func rulesFor(paths ...string) hide.Rules { return hide.Rules{Tracked: files(paths...)} }

func TestApplyHidesFromGit(t *testing.T) {
	t.Parallel()
	r := newRepo(t)
	r.write("AGENTS.md", word)
	r.write("notes/a.md", word)
	r.write("src/main.go", word)
	if w := r.apply(rulesFor("AGENTS.md", "notes/")); len(w) != 0 {
		t.Errorf("warnings = %q", w)
	}
	if got := testkit.WouldAdd(t, r.root); !slices.Equal(got, []string{"src/main.go"}) {
		t.Errorf("git add -A stages %q", got)
	}
	// A folder that becomes a file stays hidden.
	if err := os.RemoveAll(filepath.Join(r.root, "notes")); err != nil {
		t.Fatal(err)
	}
	r.write("notes", word)
	if got := testkit.WouldAdd(t, r.root); !slices.Equal(got, []string{"src/main.go"}) {
		t.Errorf("git add -A stages %q", got)
	}
	// Applying again rewrites nothing, and fewer paths means fewer entries.
	before := r.read(".git/info/exclude") + r.read(".ignore")
	r.apply(rulesFor("AGENTS.md", "notes/"))
	if after := r.read(".git/info/exclude") + r.read(".ignore"); after != before {
		t.Errorf("the second Apply changed the files:\n%s\nwas:\n%s", after, before)
	}
	r.apply(rulesFor("AGENTS.md"))
	if got := testkit.WouldAdd(t, r.root); !slices.Equal(got, []string{"notes", "src/main.go"}) {
		t.Errorf("git add -A stages %q", got)
	}
}

func TestCheckFindsCancelledRule(t *testing.T) {
	t.Parallel()
	r := newRepo(t)
	r.write(".gitignore", "!AGENTS.md\n")
	r.write(".git/info/exclude", "/AGENTS.md\n/ok.md\n")
	visible, err := hide.Check(r.root, []string{"AGENTS.md", "ok.md"})
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(visible, []string{"AGENTS.md"}) {
		t.Errorf("visible = %q, want AGENTS.md although it does not exist yet", visible)
	}
}

func TestCheckEmptyFolder(t *testing.T) {
	t.Parallel()
	r := newRepo(t)
	r.write(".gitignore", "!/notes/\n")
	if err := os.Mkdir(filepath.Join(r.root, "notes"), 0o755); err != nil {
		t.Fatal(err)
	}
	_, err := r.try(rulesFor("notes/"))
	var visible *hide.VisibleError
	if !errors.As(err, &visible) || !slices.Contains(visible.Paths, "notes") {
		t.Errorf("Apply = %v, want notes reported as visible", err)
	}
}

func TestCheckReportsFailure(t *testing.T) {
	t.Parallel()
	if _, err := hide.Check(t.TempDir(), []string{"a"}); err == nil {
		t.Error("Check outside a repository succeeded")
	}
}

func TestApplyUndoesItsEntryWhenVisible(t *testing.T) {
	t.Parallel()
	for name, before := range map[string]string{
		"with other lines":     "mine\n",
		"without a line break": "mine",
		"empty":                "",
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			r := newRepo(t)
			r.write(".gitignore", "!AGENTS.md\n")
			r.write(".git/info/exclude", before)
			if _, err := r.try(rulesFor("AGENTS.md")); err == nil {
				t.Fatal("Apply succeeded")
			}
			if got := r.read(".git/info/exclude"); got != before {
				t.Errorf("exclude = %q, want %q", got, before)
			}
			if !r.missing(".ignore") {
				t.Error(".ignore was created")
			}
		})
	}
	t.Run("missing", func(t *testing.T) {
		t.Parallel()
		r := newRepo(t)
		r.write(".gitignore", "!AGENTS.md\n")
		if err := os.RemoveAll(filepath.Dir(r.exclude)); err != nil {
			t.Fatal(err)
		}
		if _, err := r.try(rulesFor("AGENTS.md")); err == nil {
			t.Fatal("Apply succeeded")
		}
		if !r.missing(".git/info/exclude") {
			t.Error("the exclude file was left behind")
		}
	})
	t.Run("keeps earlier entries", func(t *testing.T) {
		t.Parallel()
		r := newRepo(t)
		r.apply(rulesFor("ok.md"))
		before := r.read(".git/info/exclude")
		r.write(".gitignore", "!AGENTS.md\n")
		if _, err := r.try(rulesFor("ok.md", "AGENTS.md")); err == nil {
			t.Fatal("Apply succeeded")
		}
		if got := r.read(".git/info/exclude"); got != before {
			t.Errorf("exclude = %q, want %q", got, before)
		}
	})
	t.Run("search file visible", func(t *testing.T) {
		t.Parallel()
		r := newRepo(t)
		r.write(".gitignore", "!/.ignore\n")
		_, err := r.try(rulesFor("AGENTS.md"))
		var visible *hide.VisibleError
		if !errors.As(err, &visible) || !slices.Equal(visible.Paths, []string{".ignore"}) {
			t.Errorf("Apply = %v", err)
		}
		if !r.missing(".ignore") {
			t.Error(".ignore was created although git would show it")
		}
	})
}

func TestDifficultNames(t *testing.T) {
	t.Parallel()
	names := []string{"#a", "!b", "c ", "cc  ", "d*", "[e]", "f?", `g\h`, "{i,j}", "-k", "l\tm", "n'\"o", "cafe\u0301.md", "caf\u00e9-composed.md", ":o", "tab\t", "nbsp\u00a0"}
	r := newRepo(t)
	for _, n := range names {
		r.write(n, word)
		r.write("in "+n+"/x", word)
	}
	// Not hidden: a pattern that is not escaped would match these too.
	others := []string{"dd", "e", "f1", "i", "j", "o"}
	for _, n := range others {
		r.write(n, word)
	}
	var tracked, inside []string
	for _, n := range names {
		tracked = append(tracked, n, "in "+n+"/")
		inside = append(inside, n, "in "+n+"/x")
	}
	r.apply(rulesFor(tracked...))
	if got := testkit.WouldAdd(t, r.root); !slices.Equal(got, others) {
		t.Errorf("git add -A stages %q, want %q", got, others)
	}
	want := slices.Concat(inside, others)
	slices.Sort(want)
	if got := testkit.Search(t, r.root, word); !slices.Equal(got, want) {
		t.Errorf("search finds %q\nwant %q", got, want)
	}

	if _, err := r.try(rulesFor("two\nlines")); err == nil || !strings.Contains(err.Error(), "line break") {
		t.Errorf("a line break: %v", err)
	}
}

func TestSearchRules(t *testing.T) {
	t.Parallel()
	r := newRepo(t)
	for _, f := range []string{
		"notes/a.md", "notes/.hid", "notes/.d/z", "notes/.env", "notes/sub/x", "notes/sub/.git/config", "notes/deep/.git/y",
		".claude/commands/c.md", ".claude/other", ".claude/.git/x", "src/main.go", "notes/br\neak",
	} {
		r.write(f, word)
	}
	rules := rulesFor("notes/", ".claude/commands/")
	rules.Closed = []string{"notes/.env", "notes/sub", "notes/br\neak"}
	r.apply(rules)
	want := []string{".claude/commands/c.md", "notes/.d/z", "notes/.hid", "notes/a.md", "src/main.go"}
	if got := testkit.Search(t, r.root, word); !slices.Equal(got, want) {
		t.Errorf("search finds %q\nwant %q", got, want)
	}
}

func TestSiblingsUnderDotFolder(t *testing.T) {
	t.Parallel()
	r := newRepo(t)
	for _, f := range []string{".claude/commands/a", ".claude/agents/b", ".claude/deep/er/c", ".claude/deep/no", ".claude/no", "build/keep.md", "build/no", "src/AGENTS.md", "src/main.go"} {
		r.write(f, word)
	}
	r.write(".gitignore", "build/\n")
	r.apply(rulesFor(".claude/commands/", ".claude/agents/", ".claude/deep/er/", "build/keep.md", "src/AGENTS.md"))
	want := []string{".claude/agents/b", ".claude/commands/a", ".claude/deep/er/c", "build/keep.md", "src/AGENTS.md", "src/main.go"}
	if got := testkit.Search(t, r.root, word); !slices.Equal(got, want) {
		t.Errorf("search finds %q\nwant %q", got, want)
	}
}

func TestExistingIgnoreLeftAlone(t *testing.T) {
	t.Parallel()
	r := newRepo(t)
	r.write(".ignore", "dist\n")
	w := r.apply(rulesFor("AGENTS.md"))
	if len(w) != 1 || !strings.Contains(w[0], ".ignore") {
		t.Errorf("warnings = %q", w)
	}
	if got := r.read(".ignore"); got != "dist\n" {
		t.Errorf(".ignore = %q", got)
	}
	if got := testkit.WouldAdd(t, r.root); !slices.Equal(got, []string{".ignore"}) {
		t.Errorf("the project's own .ignore must stay visible to git; stages %q", got)
	}
	if err := r.remove(); err != nil {
		t.Fatal(err)
	}
	if got := r.read(".ignore"); got != "dist\n" {
		t.Errorf("after Remove: .ignore = %q", got)
	}

	// Deleted here, but part of the project: not ours to create.
	r = newRepo(t)
	r.write(".ignore", "dist\n")
	testkit.Git(t, r.root, "add", ".ignore")
	if err := os.Remove(filepath.Join(r.root, ".ignore")); err != nil {
		t.Fatal(err)
	}
	if w := r.apply(rulesFor("AGENTS.md")); len(w) != 1 || !r.missing(".ignore") {
		t.Errorf("warnings = %q, .ignore created: %v", w, !r.missing(".ignore"))
	}
}

func TestOldBlockUntouched(t *testing.T) {
	t.Parallel()
	r := newRepo(t)
	old := "mine\n# >>> aimd managed block (do not edit by hand)\n# note\n/CLAUDE.md\n# <<< aimd managed block\nlast\n"
	r.write(".git/info/exclude", old)
	r.apply(rulesFor("AGENTS.md"))
	if got := r.read(".git/info/exclude"); !strings.HasPrefix(got, old) || !strings.Contains(got, "\n/AGENTS.md\n") {
		t.Errorf("exclude = %q", got)
	}
	if err := r.remove(); err != nil {
		t.Fatal(err)
	}
	if got := r.read(".git/info/exclude"); got != old {
		t.Errorf("exclude after Remove = %q, want %q", got, old)
	}
	if !r.missing(".ignore") {
		t.Error(".ignore is still there")
	}
	if err := r.remove(); err != nil {
		t.Errorf("Remove again: %v", err)
	}
}

func TestRemoveKeepsOtherSearchRules(t *testing.T) {
	t.Parallel()
	r := newRepo(t)
	r.apply(rulesFor("AGENTS.md"))
	r.write(".ignore", r.read(".ignore")+"dist\n")
	r.apply(rulesFor("AGENTS.md", "notes/"))
	if got := r.read(".ignore"); !strings.HasSuffix(got, "dist\n") || !strings.Contains(got, "!/notes/**") {
		t.Errorf(".ignore = %q", got)
	}
	if err := r.remove(); err != nil {
		t.Fatal(err)
	}
	if got := r.read(".ignore"); got != "dist\n" {
		t.Errorf(".ignore after Remove = %q", got)
	}
}

func TestDamagedMarkersStop(t *testing.T) {
	t.Parallel()
	const start, end = "# >>> aimd files (do not edit by hand)", "# <<< aimd files"
	for name, content := range map[string]string{
		"no end":      start + "\n/a\n",
		"no start":    "/a\n" + end + "\n",
		"twice":       start + "\n" + end + "\n" + start + "\n" + end + "\n",
		"wrong way":   end + "\n" + start + "\n",
		"nested":      start + "\n" + start + "\n" + end + "\n",
		"two endings": start + "\n" + end + "\n" + end + "\n",
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			r := newRepo(t)
			r.write(".git/info/exclude", content)
			if _, err := r.try(rulesFor("b")); err == nil {
				t.Error("Apply succeeded")
			}
			if err := r.remove(); err == nil {
				t.Error("Remove succeeded")
			}
			if got := r.read(".git/info/exclude"); got != content {
				t.Errorf("exclude = %q", got)
			}
		})
	}
}

func TestPlainFolder(t *testing.T) {
	t.Parallel()
	r := &repo{t: t, root: t.TempDir()}
	r.write("notes/a", word)
	r.apply(hide.Rules{Tracked: files("notes/")})
	if entries, _ := os.ReadDir(r.root); len(entries) != 1 {
		t.Errorf("nothing needed help, but there is now %v", entries)
	}
	r.write(".claude/commands/c", word)
	r.write(".claude/other", word)
	r.write("notes/.d/x", word)
	r.apply(hide.Rules{Tracked: files("notes/", ".claude/commands/"), Dotted: true})
	want := []string{".claude/commands/c", "notes/.d/x", "notes/a"}
	if got := testkit.Search(t, r.root, word); !slices.Equal(got, want) {
		t.Errorf("search finds %q, want %q", got, want)
	}
	if !r.missing(".aimd-restore") {
		t.Error("the staging folder was left behind")
	}
	r.apply(hide.Rules{Tracked: files("notes/")})
	if !r.missing(".ignore") {
		t.Error(".ignore stays although nothing needs it")
	}
	if err := r.remove(); err != nil {
		t.Error(err)
	}
}

func TestInProjectGit(t *testing.T) {
	t.Parallel()
	r := newRepo(t)
	for _, f := range []string{"notes/api.md", "notes/b", "AGENTS.md", "x*", "xy"} {
		r.write(f, "")
	}
	testkit.Git(t, r.root, "add", "notes/api.md", "xy")
	got, err := hide.InProjectGit(r.root, files("notes/", "AGENTS.md", "x*"))
	if err != nil || !slices.Equal(got, []string{"notes/api.md"}) {
		t.Errorf("InProjectGit = %q, %v", got, err)
	}
	if got, err := hide.InProjectGit(r.root, nil); err != nil || len(got) != 0 {
		t.Errorf("InProjectGit of nothing = %q, %v", got, err)
	}
}

func TestOnOtherBranches(t *testing.T) {
	t.Parallel()
	r := newRepo(t)
	r.write("README", "")
	testkit.Git(t, r.root, "add", "-A")
	testkit.Git(t, r.root, "commit", "-qm", "1")
	testkit.Git(t, r.root, "switch", "-qc", "feature/x")
	r.write("AGENTS.md", "")
	r.write("notes/a", "")
	testkit.Git(t, r.root, "add", "-A")
	testkit.Git(t, r.root, "commit", "-qm", "2")
	testkit.Git(t, r.root, "update-ref", "refs/remotes/origin/dev", "HEAD")
	testkit.Git(t, r.root, "switch", "-q", "main")
	got, _, err := hide.OnOtherBranches(r.root, files("AGENTS.md", "notes/", "other"))
	if err != nil {
		t.Fatal(err)
	}
	both := []string{"feature/x", "origin/dev"}
	if len(got) != 2 || !slices.Equal(got["AGENTS.md"], both) || !slices.Equal(got["notes"], both) {
		t.Errorf("OnOtherBranches = %q", got)
	}
	// The branch in use is not another branch.
	testkit.Git(t, r.root, "switch", "-q", "feature/x")
	testkit.Git(t, r.root, "update-ref", "-d", "refs/remotes/origin/dev")
	if got, unread, err := hide.OnOtherBranches(r.root, files("AGENTS.md")); err != nil || len(got)+len(unread) != 0 {
		t.Errorf("OnOtherBranches = %q, %v", got, err)
	}
	if got, unread, err := hide.OnOtherBranches(newRepo(t).root, files("AGENTS.md")); err != nil || len(got)+len(unread) != 0 {
		t.Errorf("in an empty repository: %q, %v", got, err)
	}
}

func TestOtherWorktreeSpelling(t *testing.T) {
	if runtime.GOOS != "darwin" {
		t.Skip("only macOS treats both spellings as one name")
	}
	t.Parallel()
	r := newRepo(t)
	r.write("cafe\u0301/x", word)
	r.apply(rulesFor("cafe\u0301/"))
	if got := testkit.WouldAdd(t, r.root); len(got) != 0 {
		t.Errorf("git add -A stages %q", got)
	}
	if got, err := hide.InProjectGit(r.root, files("cafe\u0301/")); err != nil || len(got) != 0 {
		t.Errorf("InProjectGit = %q, %v", got, err)
	}
	testkit.Git(t, r.root, "add", "-f", "caf\u00e9/x")
	if got, err := hide.InProjectGit(r.root, files("cafe\u0301/")); err != nil || len(got) != 1 {
		t.Errorf("InProjectGit = %q, %v", got, err)
	}
}
