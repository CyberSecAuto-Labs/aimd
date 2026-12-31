package engine_test

import (
	"embed"
	"encoding/json"
	"fmt"
	"maps"
	"math/rand/v2"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/CyberSecAuto-Labs/aimd/internal/engine"
	"github.com/CyberSecAuto-Labs/aimd/internal/history"
	"github.com/CyberSecAuto-Labs/aimd/internal/testkit"
)

// Random sequences of steps on two projects, compared after every step with a simple
// model: what is on disk, what is saved, and which contents must never get lost. The
// real state is read with plain git and from the disk, never through aimd.
//
//	AIMD_SEQ_SEED=17 go test -run TestRandomSequences ./internal/engine
//
// runs one sequence again, and AIMD_SEQ_COUNT sets how many there are. Put the steps
// that a failure prints into a file in testdata/sequences, where they run every time.

const (
	sequences   = 200
	stepsInEach = 30
)

//go:embed testdata/sequences
var replays embed.FS

// A step is one line: what to do, in which project, with which path, and a number
// whose meaning depends on the step.
type step struct {
	do, in, path string
	n            int
}

func (s step) String() string { return fmt.Sprintf("%s %s %s %d", s.do, s.in, s.path, s.n) }

var pool = map[string][]string{
	"app":   {"AGENTS.md", "notes/a", "notes/b", "notes/d/c", "notes/.env"},
	"plain": {"todo/x", "todo/y", "todo/z"},
}

var roots = map[string][]string{"app": {"AGENTS.md", "notes"}, "plain": {"todo"}}

func randomSteps(seed uint64) []step {
	r := rand.New(rand.NewPCG(seed, 0)) //nolint:gosec // it must be repeatable
	pick := func(from []string) string { return from[r.IntN(len(from))] }
	kinds := []string{
		"edit", "edit", "edit", "edit", "edit", "edit", "delete", "delete", "delete",
		"save", "save", "save", "save-yes", "missing", "restore", "restore", "restore-version", "restore-version",
		"untrack", "track", "offline", "online", "elsewhere", "keep", "hours", "late",
	}
	var out []step
	for range stepsInEach {
		s := step{do: pick(kinds), in: pick([]string{"app", "app", "plain"}), n: r.IntN(60)}
		s.path = pick(pool[s.in])
		switch s.do {
		case "untrack", "track":
			s.path = pick(append(slices.Clone(roots[s.in]), s.path))
		case "restore", "restore-version", "late":
			if r.IntN(3) == 0 {
				s.path = pick(roots[s.in])
			}
		}
		out = append(out, s)
		if r.IntN(5) == 0 {
			// The next command is stopped at its n-th step, if it has that many.
			out = append(out, step{"stop", s.in, "-", r.IntN(45)})
		}
	}
	return out
}

func parseSteps(t *testing.T, text string) []step {
	t.Helper()
	var out []step
	for _, l := range strings.Split(text, "\n") {
		if l == "" || strings.HasPrefix(l, "#") {
			continue
		}
		f := strings.Fields(l)
		n, err := strconv.Atoi(f[len(f)-1])
		if len(f) != 4 || err != nil {
			t.Fatalf("not a step: %q", l)
		}
		out = append(out, step{f[0], f[1], f[2], n})
	}
	return out
}

func TestRandomSequences(t *testing.T) {
	var names []string
	var runs [][]step
	files, err := replays.ReadDir("testdata/sequences")
	if err != nil {
		t.Fatal(err)
	}
	for _, f := range files {
		b, err := replays.ReadFile("testdata/sequences/" + f.Name())
		if err != nil {
			t.Fatal(err)
		}
		names, runs = append(names, strings.TrimSuffix(f.Name(), ".txt")), append(runs, parseSteps(t, string(b)))
	}
	first, count := uint64(0), uint64(sequences)
	if s := os.Getenv("AIMD_SEQ_COUNT"); s != "" {
		if count, err = strconv.ParseUint(s, 10, 64); err != nil {
			t.Fatal(err)
		}
	}
	if s := os.Getenv("AIMD_SEQ_SEED"); s != "" {
		if first, err = strconv.ParseUint(s, 10, 64); err != nil {
			t.Fatal(err)
		}
		count = 1
	}
	for seed := first; seed < first+count; seed++ {
		names, runs = append(names, fmt.Sprintf("seed-%d", seed)), append(runs, randomSteps(seed))
	}
	testkit.Each(t, names, func(t *testing.T, i int) {
		m := newModel(t)
		for n, s := range runs[i] {
			m.now = s.String()
			m.run(s)
			if t.Failed() {
				var all []string
				for _, s := range runs[i][:n+1] {
					all = append(all, s.String())
				}
				t.Fatalf("after these steps:\n%s", strings.Join(all, "\n"))
			}
		}
	})
}

// side is one project in the model.
type side struct {
	*testkit.Folder
	disk     files
	saved    files // on the store's branch
	last     files // the last save that was not a restore's backup
	tracked  []string
	except   []string
	versions []version
	// replaced has what restores replaced, and until when a copy must stay on disk.
	replaced []replaced
}

type version struct {
	id    string
	files files
}

type replaced struct {
	path, content string
	until         time.Time
}

type model struct {
	t       *testing.T
	w       *testkit.World
	sides   map[string]*side
	now     string // the present step
	count   int    // makes every content unique
	stop    int    // stop the next command there, or -1
	unknown bool   // aimd reported unknown saves
}

func newModel(t *testing.T) *model {
	w := tracked(t)
	m := &model{t: t, w: w, stop: -1, sides: map[string]*side{
		"app": {Folder: w.Git, tracked: roots["app"],
			disk: files{"AGENTS.md": "agents 1", "notes/a": "a 1", "notes/b": "b 1", "src/main.go": "package main"}},
		"plain": {Folder: w.Plain, tracked: roots["plain"], disk: files{"todo/x": "x 1"}},
	}}
	for _, s := range m.sides {
		s.saved = m.branch(s)
		s.last = s.saved
		m.remember(s)
	}
	return m
}

func below(p, dir string) bool { return p == dir || strings.HasPrefix(p, dir+"/") }

func anyAbove(p string, dirs []string) bool {
	return slices.ContainsFunc(dirs, func(d string) bool { return below(p, d) })
}

func (s *side) covers(p string) bool { return anyAbove(p, s.tracked) && !anyAbove(p, s.except) }

func (m *model) errorf(format string, args ...any) {
	m.t.Helper()
	m.t.Errorf(m.now+": "+format, args...)
}

func (m *model) branch(s *side) files {
	return testkit.BranchFiles(m.t, m.w.StoreDir(), s.Key)
}

// answered returns the secrets the user said yes to, from aimd's own record.
func (m *model) answered(s *side) map[string]bool {
	b, err := os.ReadFile(filepath.Join(m.w.Home, "record.json"))
	if err != nil {
		m.t.Fatal(err)
	}
	var record struct {
		Answers map[string]map[string]struct{ Save bool }
	}
	if err := json.Unmarshal(b, &record); err != nil {
		m.t.Fatal(err)
	}
	yes := map[string]bool{}
	for p, a := range record.Answers[s.Key] {
		yes[p] = a.Save
	}
	return yes
}

// remember adds the present save to the versions, if it is a new one.
func (m *model) remember(s *side) {
	id := headOf(m.t, m.w)
	if len(s.versions) == 0 || s.versions[len(s.versions)-1].id != id {
		s.versions = append(s.versions, version{id, m.branch(s)})
	}
}

// savedAfter returns what a save should lead to.
func (m *model) savedAfter(s *side, yes bool) files {
	want, known := maps.Clone(s.saved), m.answered(s)
	maps.Copy(want, s.last) // what is held back stays as last saved, not as backed up
	for p := range want {
		if !anyAbove(p, s.tracked) {
			delete(want, p)
		}
	}
	for p, c := range s.disk {
		if s.covers(p) && (path.Base(p) != ".env" || yes || known[p]) {
			want[p] = c
		}
	}
	var gone []string
	empty := false
	for p := range want {
		if _, there := s.disk[p]; there || !s.covers(p) {
			continue
		}
		gone = append(gone, p)
		for _, dir := range s.tracked {
			if below(p, dir) && p != dir && !slices.ContainsFunc(slices.Collect(maps.Keys(s.disk)), func(d string) bool { return below(d, dir) }) {
				empty = true
			}
		}
	}
	if yes || len(gone) == 1 && !empty {
		for _, p := range gone {
			delete(want, p)
		}
	}
	return want
}

func (m *model) run(st step) {
	s := m.sides[st.in]
	m.w.Ask = nil
	switch st.do {
	case "edit":
		m.count++
		s.disk[st.path] = fmt.Sprintf("content %d", m.count)
		s.Write(st.path, s.disk[st.path])
	case "delete":
		delete(s.disk, st.path)
		s.Remove(st.path)
	case "stop":
		m.stop = st.n
	case "hours":
		m.w.Now = m.w.Now.Add(time.Duration(st.n) * time.Hour)
	case "offline", "online":
		m.connect(st.do == "online")
	case "elsewhere":
		m.elsewhere()
	case "keep":
		m.keepMine()
	case "save", "save-yes":
		if st.do == "save-yes" {
			m.w.Ask = yes{}
		}
		m.saving(s, m.savedAfter(s, m.w.Ask != nil), func(e *engine.Engine) (engine.Report, error) {
			return e.Save(m.w.Project(e, s.Folder), "save") //nolint:wrapcheck // a test
		})
	case "track", "untrack":
		m.tracking(s, st)
	case "missing", "restore", "restore-version", "late":
		m.restoring(s, st)
	default:
		m.t.Fatalf("unknown step %q", st)
	}
	for _, s := range m.sides {
		m.checkKept(s)
	}
}

func (m *model) connect(online bool) {
	from, to := m.w.Remote, m.w.Remote+".away"
	if online {
		from, to = to, from
	}
	if _, err := os.Stat(from); err == nil {
		rename(m.t, from, to)
	}
}

// elsewhere saves something from another machine.
func (m *model) elsewhere() {
	if _, err := os.Stat(m.w.Remote); err != nil {
		return
	}
	other := filepath.Join(m.t.TempDir(), "other")
	testkit.Git(m.t, m.w.StoreDir(), "clone", "-q", m.w.Remote, other)
	testkit.Git(m.t, other, "commit", "-q", "--allow-empty", "-m", "elsewhere")
	testkit.Git(m.t, other, "push", "-q", "origin", "main")
}

func (m *model) keepMine() {
	if !m.unknown {
		return
	}
	if _, err := m.w.Engine().Store.KeepMine("laptop"); err != nil {
		m.errorf("%v", err)
	}
	m.unknown = false
}

// command runs one of aimd's commands, or a part of it. It returns whether the
// command was stopped.
func (m *model) command(e *engine.Engine, op func() error) (stopped bool, err error) {
	if m.stop < 0 {
		return false, op()
	}
	n := m.stop
	m.stop = -1
	at, err := testkit.StopAt(e, n, op)
	if at != "" {
		m.now += " (stopped at " + at + ")"
	}
	return at != "", err //nolint:wrapcheck // a test
}

// saving runs a command that ends in a save, and compares.
func (m *model) saving(s *side, want files, op func(e *engine.Engine) (engine.Report, error)) {
	before := s.Snapshot()
	e := m.w.Engine()
	var r engine.Report
	stopped, err := m.command(e, func() (err error) {
		r, err = op(e)
		return err
	})
	if err != nil {
		m.errorf("%v", err)
	}
	// Saving never changes project files.
	if d := projectChanges(before, s.Snapshot()); len(d) != 0 {
		m.errorf("changed in the project:\n%s", strings.Join(d, "\n"))
	}
	got := m.branch(s)
	if !maps.Equal(got, want) && (!stopped || !m.halfway(s, got)) {
		m.errorf("saved %q\nwant %q", got, want)
	}
	if !stopped {
		s.last = got
		m.unknown = r.Push == history.UnknownSaves
		m.checkPushed(r.Push)
	}
	m.settle(s, got)
}

// halfway reports whether got is an allowed state after a stopped command: the one
// before it, or that with late edits of an earlier restore, which come first.
func (m *model) halfway(s *side, got files) bool {
	return !slices.ContainsFunc(testkit.Diff(s.saved, got), func(d string) bool {
		p, _, _ := strings.Cut(d, ": ")
		return !slices.ContainsFunc(s.replaced, func(r replaced) bool { return r.path == p && r.content == got[p] })
	})
}

// settle takes over the present state, which was found to be right.
func (m *model) settle(s *side, saved files) {
	s.saved = saved
	s.last = m.lastSave(s)
	m.remember(s)
	m.checkHidden(s)
}

// lastSave finds the last save that is not a backup, with plain git.
func (m *model) lastSave(s *side) files {
	log := testkit.Git(m.t, m.w.StoreDir(), "log", "--first-parent", "--format=%H %(trailers:key=Aimd-Project,valueonly,separator=) %(trailers:key=Aimd-Verb,valueonly,separator=)", "main")
	for _, l := range strings.Split(log, "\n") {
		if f := strings.Fields(l); len(f) == 3 && f[1] == s.Key && f[2] != "backup" {
			return testkit.FilesAt(m.t, m.w.StoreDir(), f[0], s.Key)
		}
	}
	return nil
}

func (m *model) checkPushed(state history.PushState) {
	if state != history.Pushed && state != history.NothingToPush {
		return
	}
	if here, there := headOf(m.t, m.w), strings.TrimSpace(testkit.Git(m.t, m.w.Remote, "rev-parse", "main")); here != there {
		m.errorf("%v, but the store is at %s and the remote at %s", state, here, there)
	}
}

// checkHidden reads what the branch says is tracked, and runs a real git add, which
// must not have any of it.
func (m *model) checkHidden(s *side) {
	var info struct {
		Tracked []struct{ Path string }
		Except  []string
	}
	if err := json.Unmarshal([]byte(testkit.Git(m.t, m.w.StoreDir(), "cat-file", "blob", "main:projects/"+s.Key+"/project.json")), &info); err != nil {
		m.t.Fatal(err)
	}
	s.tracked, s.except = nil, info.Except
	for _, t := range info.Tracked {
		s.tracked = append(s.tracked, t.Path)
	}
	if s.Folder != m.w.Git {
		return
	}
	for _, p := range testkit.WouldAdd(m.t, s.Root) {
		if anyAbove(p, s.tracked) || p == ".ignore" {
			m.errorf("git add -A would stage %s", p)
		}
	}
}

// checkKept looks for everything restores replaced: in a commit for good, and on
// disk for a day.
func (m *model) checkKept(s *side) {
	if len(s.replaced) == 0 {
		return
	}
	disk := contentsOf(m.t, s.Folder)
	commits := map[string][]string{}
	for _, r := range s.replaced {
		if _, ok := commits[r.path]; !ok {
			commits[r.path] = m.w.Contents(s.Folder, r.path)
		}
		if !slices.Contains(commits[r.path], r.content) {
			m.errorf("%s: %q was replaced and is in no save", r.path, r.content)
		}
		if m.w.Now.Before(r.until) && !slices.Contains(disk, r.content) {
			m.errorf("%s: the copy of %q is gone before a day is over", r.path, r.content)
		}
	}
}

func without(paths []string, path string) []string {
	return slices.DeleteFunc(slices.Clone(paths), func(p string) bool { return p == path })
}

func (m *model) tracking(s *side, st step) {
	there := slices.ContainsFunc(slices.Collect(maps.Keys(s.disk)), func(p string) bool { return below(p, st.path) })
	is := s.covers(st.path)
	if st.do == "track" && (is || !there || !slices.Contains(roots[st.in], st.path) && !slices.Contains(s.except, st.path)) ||
		st.do == "untrack" && !is {
		return // nothing to do, or refused, which other tests check
	}
	switch {
	case st.do == "track" && slices.Contains(s.except, st.path):
		s.except = without(s.except, st.path)
	case st.do == "track":
		s.tracked = append(slices.Clone(s.tracked), st.path)
	case slices.Contains(s.tracked, st.path):
		s.tracked = without(s.tracked, st.path)
		s.except = slices.DeleteFunc(slices.Clone(s.except), func(p string) bool { return below(p, st.path) })
	default:
		s.except = append(slices.Clone(s.except), st.path)
	}
	m.saving(s, m.savedAfter(s, false), func(e *engine.Engine) (engine.Report, error) {
		full := filepath.Join(s.Root, st.path)
		if st.do == "track" {
			return e.Track([]string{full}) //nolint:wrapcheck // a test
		}
		return e.Untrack(full) //nolint:wrapcheck // a test
	})
}

func (m *model) restoring(s *side, st step) {
	source, req := s.last, engine.RestoreRequest{}
	if st.do != "missing" {
		req.Paths = []string{st.path}
	}
	if st.do == "restore-version" {
		v := s.versions[st.n%len(s.versions)]
		source, req.Version = v.files, v.id
	}
	exp := m.expect(s, st, source)

	e := m.w.Engine()
	var r engine.RestoreReport
	op := func() (err error) {
		r, err = e.Restore(m.w.Project(e, s.Folder), req)
		return err //nolint:wrapcheck // a test
	}
	if st.do == "late" {
		m.lateEdit(s, st, op, e)
		return
	}
	stopped, err := m.command(e, op)
	if !exp.possible {
		if err == nil && !stopped {
			m.errorf("restored a path that is not in the version, or in an untracked folder")
		}
		return
	}
	if err != nil {
		m.errorf("%v", err)
	}
	m.compareRestored(s, exp, stopped)
	if !stopped {
		if len(r.Late) != 0 {
			m.errorf("late edits reported: %q", r.Late)
		}
		m.checkPushed(r.Push)
	}
}

// expected is what a restore should come to.
type expected struct {
	possible     bool
	disk, backup files
	over         []replaced
}

func (m *model) expect(s *side, st step, source files) expected {
	known := m.answered(s)
	exp := expected{possible: st.do == "missing", disk: maps.Clone(s.disk), backup: maps.Clone(s.saved)}
	except := s.except
	if st.do != "missing" {
		except = without(except, st.path) // tracked again
		if anyAbove(st.path, except) {
			return exp
		}
	}
	for p, c := range source {
		switch now, there := s.disk[p]; {
		case st.do == "missing":
			if s.covers(p) && !there {
				exp.disk[p] = c
			}
		case !below(p, st.path):
		case anyAbove(p, except), there && now != c && path.Base(p) == ".env" && !known[p]:
			exp.possible = true // stays: it is untracked, or cannot be saved
		default:
			exp.possible = true
			exp.disk[p] = c
			if there && now != c {
				exp.over = append(exp.over, replaced{p, now, m.w.Now.Add(24 * time.Hour)})
				exp.backup[p] = now
			}
		}
	}
	return exp
}

func (m *model) compareRestored(s *side, exp expected, stopped bool) {
	got := s.files()
	for p := range exp.disk {
		if c, there := got[p]; c != exp.disk[p] && (!stopped || c != s.disk[p] || there != (s.disk[p] != "")) {
			m.errorf("%s is %q, want %q", p, c, exp.disk[p])
		}
	}
	for _, o := range exp.over {
		if got[o.path] != o.content {
			s.replaced = append(s.replaced, o)
		}
	}
	saved := m.branch(s)
	if !stopped && !maps.Equal(saved, exp.backup) || stopped && !maps.Equal(saved, exp.backup) && !maps.Equal(saved, s.saved) {
		m.errorf("saved %q\nwant %q", saved, exp.backup)
	}
	s.disk = got
	m.settle(s, saved)
}

// lateEdit restores while an editor writes a file at one of the steps.
func (m *model) lateEdit(s *side, st step, op func() error, e *engine.Engine) {
	target := st.path
	if slices.Contains(roots[st.in], target) && target != "AGENTS.md" {
		target = pool[st.in][1]
	}
	before := s.disk[target]
	m.count++
	late := fmt.Sprintf("late %d", m.count)
	n := st.n % 25
	written := false
	e.Step = func(string) error {
		if n--; n == -1 {
			s.Write(target, late)
			written = true
		}
		return nil
	}
	m.stop = -1
	err := op() // may refuse
	s.disk = s.files()
	saves := m.w.Contents(s.Folder, target)
	disk := contentsOf(m.t, s.Folder)
	for _, c := range []string{before, late} {
		if c == "" || c == late && !written || c == before && s.disk[target] == late {
			continue // never there, or overwritten by the editor itself
		}
		if !slices.Contains(saves, c) && !slices.Contains(disk, c) {
			m.errorf("%q is lost (Restore = %v)", c, err)
		}
	}
	m.settle(s, m.branch(s))
}

// files returns the project's files as they are on disk, without aimd's.
func (s *side) files() files {
	s.T.Helper()
	found := files{}
	for name, text := range s.Snapshot() {
		mode, content, _ := strings.Cut(text, " ")
		if strings.HasPrefix(mode, "-") && !strings.HasPrefix(name, ".git/") && !strings.HasPrefix(name, ".aimd-restore/") && name != ".ignore" {
			found[name] = content
		}
	}
	return found
}

// contentsOf returns the content of every file in a project and in aimd's folder.
func contentsOf(t *testing.T, f *testkit.Folder) []string {
	t.Helper()
	var found []string
	for _, text := range f.Snapshot() {
		if mode, content, _ := strings.Cut(text, " "); strings.HasPrefix(mode, "-") {
			found = append(found, content)
		}
	}
	return found
}
