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

	"github.com/CyberSecAuto-Labs/aimd/internal/capture"
	"github.com/CyberSecAuto-Labs/aimd/internal/engine"
	"github.com/CyberSecAuto-Labs/aimd/internal/history"
	"github.com/CyberSecAuto-Labs/aimd/internal/testkit"
)

// Random sequences of steps on two projects, compared after every step with a simple
// model: what is on disk, what is saved and tracked, which secrets were approved, where
// the remote is, and which contents must never get lost. The model follows from the
// steps alone. The real state is read with plain git and from the disk, never through
// aimd, and is taken over only after a command was stopped, if it is one of the few
// states that are allowed then.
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

// state is what one commit on the store's branch says about a project.
type state struct {
	files           files
	tracked, except []string
}

func (a state) equal(b state) bool {
	same := func(x, y []string) bool {
		return slices.Equal(slices.Sorted(slices.Values(x)), slices.Sorted(slices.Values(y)))
	}
	return maps.Equal(a.files, b.files) && same(a.tracked, b.tracked) && same(a.except, b.except)
}

func (a state) String() string {
	return fmt.Sprintf("%q, tracked %q without %q", a.files, a.tracked, a.except)
}

func (a state) covers(p string) bool { return anyAbove(p, a.tracked) && !anyAbove(p, a.except) }

// side is one project in the model.
type side struct {
	*testkit.Folder
	disk     files
	saved    state // on the store's branch
	last     state // the last save that was not a restore's backup
	backedUp bool  // there is such a backup after the last save
	approved map[string]bool
	versions []version
	// replaced has what restores replaced, and until when a copy must stay on disk.
	replaced []replaced
}

type version struct {
	id string
	state
}

type replaced struct {
	path, content string
	until         time.Time
	late          bool // written at the last moment, so maybe not saved yet
}

type model struct {
	t     *testing.T
	w     *testkit.World
	sides map[string]*side
	known map[string]state // commits that were read, by id and project
	now   string           // the present step
	count int              // makes every content unique
	stop  int              // stop the next command there, or -1

	online bool
	remote string // the commit the remote's branch is at
	// foreign is the newest commit from elsewhere, if the remote has one. aimd has
	// heard of seen, and the user accepted to go on without accepted.
	foreign, seen, accepted string
}

func newModel(t *testing.T) *model {
	w := tracked(t)
	m := &model{t: t, w: w, stop: -1, online: true, known: map[string]state{}, sides: map[string]*side{
		"app": {Folder: w.Git,
			disk:  files{"AGENTS.md": "agents 1", "notes/a": "a 1", "notes/b": "b 1", "src/main.go": "package main"},
			saved: state{files: trackedFiles, tracked: roots["app"]}},
		"plain": {Folder: w.Plain,
			disk:  files{"todo/x": "x 1"},
			saved: state{files: files{"todo/x": "x 1"}, tracked: roots["plain"]}},
	}}
	m.remote = headOf(t, w)
	for _, s := range m.sides {
		s.last, s.approved = s.saved, map[string]bool{}
		m.checkStill(s, s.Snapshot())
		m.remember(s)
	}
	return m
}

func below(p, dir string) bool { return p == dir || strings.HasPrefix(p, dir+"/") }

func anyAbove(p string, dirs []string) bool {
	return slices.ContainsFunc(dirs, func(d string) bool { return below(p, d) })
}

func without(paths []string, path string) []string {
	return slices.DeleteFunc(slices.Clone(paths), func(p string) bool { return p == path })
}

func secret(p string) bool { return path.Base(p) == ".env" }

func (m *model) errorf(format string, args ...any) {
	m.t.Helper()
	m.t.Errorf(m.now+": "+format, args...)
}

// stateAt reads a commit with plain git. A commit never changes, so once is enough.
func (m *model) stateAt(s *side, commit string) state {
	if st, ok := m.known[commit+s.Key]; ok {
		return st
	}
	var info struct {
		Tracked []struct{ Path string }
		Except  []string
	}
	if err := json.Unmarshal([]byte(testkit.Git(m.t, m.w.StoreDir(), "cat-file", "blob", commit+":projects/"+s.Key+"/project.json")), &info); err != nil {
		m.t.Fatal(err)
	}
	st := state{files: testkit.FilesAt(m.t, m.w.StoreDir(), commit, s.Key), except: info.Except}
	for _, t := range info.Tracked {
		st.tracked = append(st.tracked, t.Path)
	}
	m.known[commit+s.Key] = st
	return st
}

func (m *model) branch(s *side) state { return m.stateAt(s, headOf(m.t, m.w)) }

// answers returns the secrets that aimd remembers a yes for.
func (m *model) answers(s *side) map[string]bool {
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
		if yes[p] = a.Save; !a.Save {
			m.errorf("aimd remembers a no for %s, which nobody said", p)
		}
	}
	return yes
}

// verbsSince returns what the commits after one are, newest first.
func (m *model) verbsSince(s *side, head string) []string {
	var verbs []string
	for _, l := range m.log(head + "..main") {
		if l.key != s.Key {
			m.errorf("%s saved the project %q", l.id, l.key)
		}
		verbs = append(verbs, l.verb)
	}
	return verbs
}

type logged struct{ id, key, verb string }

func (m *model) log(commits string) []logged {
	out := testkit.Git(m.t, m.w.StoreDir(), "log", "--first-parent", "--format=%H,%(trailers:key=Aimd-Project,valueonly,separator=),%(trailers:key=Aimd-Verb,valueonly,separator=)", commits)
	var all []logged
	for _, l := range strings.Split(strings.TrimSpace(out), "\n") {
		if f := strings.Split(l, ","); len(f) == 3 {
			all = append(all, logged{f[0], f[1], f[2]})
		}
	}
	return all
}

// remember adds the present save to the versions, if it is a new one.
func (m *model) remember(s *side) {
	id := headOf(m.t, m.w)
	if len(s.versions) == 0 || s.versions[len(s.versions)-1].id != id {
		s.versions = append(s.versions, version{id, s.saved})
	}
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
	case "want": // only in the files: this file must have what the n-th edit wrote
		if got, want := s.Read(st.path), fmt.Sprintf("content %d", st.n); got != want {
			m.errorf("%s is %q, want %q", st.path, got, want)
		}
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
	default:
		m.commandIn(s, st)
	}
	for _, s := range m.sides {
		m.checkKept(s)
	}
}

// commandIn runs one of aimd's commands in a project, which must not touch the other.
func (m *model) commandIn(s *side, st step) {
	other := m.sides["app"]
	if s == other {
		other = m.sides["plain"]
	}
	before := other.Snapshot()
	switch st.do {
	case "save", "save-yes":
		if st.do == "save-yes" {
			m.w.Ask = yes{}
		}
		m.saving(s, s.after(s.saved.tracked, s.saved.except, m.w.Ask != nil), func(e *engine.Engine) (engine.Report, error) {
			return e.Save(m.w.Project(e, s.Folder), "save") //nolint:wrapcheck // a test
		})
	case "track", "untrack":
		m.tracking(s, st)
	case "missing", "restore", "restore-version":
		m.restoring(s, st)
	case "late":
		m.lateEdit(s, st)
	default:
		m.t.Fatalf("unknown step %q", st)
	}
	m.checkStill(other, before)
}

// checkStill checks that nothing happened to a project: not in its folder, in the
// store or in what aimd remembers.
func (m *model) checkStill(s *side, before map[string]string) {
	if d := testkit.Diff(before, s.Snapshot()); len(d) != 0 {
		m.errorf("changed in %s:\n%s", s.Key, strings.Join(d, "\n"))
	}
	if got := m.branch(s); !got.equal(s.saved) {
		m.errorf("saved for %s: %v\nwant %v", s.Key, got, s.saved)
	}
	if got := m.answers(s); !maps.Equal(got, s.approved) {
		m.errorf("approved in %s: %v, want %v", s.Key, got, s.approved)
	}
}

func (m *model) connect(online bool) {
	if online == m.online {
		return
	}
	m.online = online
	if online {
		rename(m.t, m.w.Remote+".away", m.w.Remote)
	} else {
		rename(m.t, m.w.Remote, m.w.Remote+".away")
	}
}

// elsewhere saves something from another machine.
func (m *model) elsewhere() {
	if !m.online {
		return
	}
	m.count++
	other := filepath.Join(m.t.TempDir(), "other")
	testkit.Git(m.t, m.w.StoreDir(), "clone", "-q", m.w.Remote, other)
	file := "projects/" + m.sides["app"].Key + "/files/AGENTS.md"
	if err := os.MkdirAll(filepath.Dir(filepath.Join(other, file)), 0o700); err != nil {
		m.t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(other, file), fmt.Appendf(nil, "elsewhere %d", m.count), 0o600); err != nil {
		m.t.Fatal(err)
	}
	testkit.Git(m.t, other, "add", file)
	testkit.Git(m.t, other, "commit", "-q", "-m", "elsewhere")
	testkit.Git(m.t, other, "push", "-q", "origin", "main")
	m.remote = strings.TrimSpace(testkit.Git(m.t, other, "rev-parse", "HEAD"))
	m.foreign = m.remote
}

// unknown reports whether the remote has saves from elsewhere that nobody accepted.
func (m *model) unknown() bool { return m.foreign != m.accepted }

// keepMine goes on with this machine's files, and keeps the others in the history.
func (m *model) keepMine() {
	if m.seen == m.accepted {
		return // aimd has not heard of anything
	}
	before := headOf(m.t, m.w)
	if _, err := m.w.Engine().Store.KeepMine("laptop"); err != nil {
		m.errorf("%v", err)
		return
	}
	git := func(args ...string) string { return testkit.Git(m.t, m.w.StoreDir(), args...) }
	parents := strings.Fields(git("rev-list", "--parents", "-1", "main"))[1:]
	if len(parents) != 2 || parents[0] != before || parents[1] != m.seen && parents[1] != m.foreign {
		m.errorf("joined %q, want %s and %s", parents, before, m.seen)
		return
	}
	if d := git("diff", "--name-only", before, "main"); d != "" {
		m.errorf("keeping this machine's files changed %s", d)
	}
	m.seen, m.accepted = parents[1], parents[1]
}

// checkRemote checks where the remote's branch is after a command, and what the
// command says about it, unless it was stopped or refused.
func (m *model) checkRemote(finished bool, state history.PushState) {
	at := m.w.Remote
	if !m.online {
		at += ".away"
	}
	here, there := headOf(m.t, m.w), strings.TrimSpace(testkit.Git(m.t, at, "rev-parse", "main"))
	mayPush := m.online && !m.unknown()
	if there != m.remote && (!mayPush || there != here) || finished && mayPush && there != here {
		m.errorf("the remote is at %s, was at %s, and the store is at %s", there, m.remote, here)
	}
	if finished {
		want := history.Pushed
		switch {
		case !m.online:
			want = history.Offline
		case m.unknown():
			want, m.seen = history.UnknownSaves, m.foreign
		case m.remote == here:
			want = history.NothingToPush
		}
		if state != want {
			m.errorf("aimd says %v, want %v", state, want)
		}
	}
	if m.remote = there; mayPush && there == here {
		m.foreign, m.seen, m.accepted = "", "", ""
	}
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

// saveOutcome is what a save should come to.
type saveOutcome struct {
	state
	approved                map[string]bool
	added, changed, removed []string
	held                    map[string]capture.Reason
}

// after returns what a save should lead to. all is whether the user says yes to
// everything; otherwise nobody is asked.
func (s *side) after(tracked, except []string, all bool) saveOutcome {
	before := maps.Clone(s.saved.files)
	maps.Copy(before, s.last.files) // what is held back stays as last saved, not as backed up
	out := saveOutcome{state: state{files: files{}, tracked: tracked, except: except}, approved: map[string]bool{}, held: map[string]capture.Reason{}}
	want := out.files
	for p, c := range before {
		if anyAbove(p, tracked) {
			want[p] = c
		}
	}
	for p, c := range s.disk {
		switch {
		case !out.covers(p):
		case secret(p) && !all && !s.approved[p]:
			out.held[p] = capture.LikelySecret
		default:
			want[p] = c
			if secret(p) {
				out.approved[p] = true
			}
		}
	}
	gone, empty := s.gone(out.state)
	for _, p := range gone {
		if all || len(gone) == 1 && !empty {
			delete(want, p)
			out.removed = append(out.removed, p)
		} else {
			out.held[p] = capture.Deleted
		}
	}
	for p, c := range want {
		if old, known := before[p]; !known {
			out.added = append(out.added, p)
		} else if old != c {
			out.changed = append(out.changed, p)
		}
	}
	for _, l := range [][]string{out.added, out.changed, out.removed} {
		slices.Sort(l)
	}
	return out
}

// gone returns the files of st that are not on disk, and whether a tracked folder has
// nothing else.
func (s *side) gone(st state) (gone []string, empty bool) {
	for p := range st.files {
		if _, there := s.disk[p]; there || !st.covers(p) {
			continue
		}
		gone = append(gone, p)
		for _, dir := range st.tracked {
			if below(p, dir) && p != dir && !slices.ContainsFunc(slices.Collect(maps.Keys(s.disk)), func(d string) bool { return below(d, dir) }) {
				empty = true
			}
		}
	}
	return gone, empty
}

// saving runs a command that ends in a save, and compares.
func (m *model) saving(s *side, want saveOutcome, op func(e *engine.Engine) (engine.Report, error)) {
	before, head := s.Snapshot(), headOf(m.t, m.w)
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
	m.checkRemote(!stopped && err == nil, r.Push)

	got, yes := m.branch(s), m.answers(s)
	verbs := m.verbsSince(s, head)
	backups := slices.Contains(verbs, "backup")
	made := slices.ContainsFunc(verbs, func(v string) bool { return v != "backup" })
	needed := !want.equal(s.saved) || s.backedUp || backups
	if !stopped {
		m.checkReport(r, want, made)
	}
	switch {
	case made || !stopped && !needed:
		if !got.equal(want.state) {
			m.errorf("saved %v\nwant %v", got, want.state)
		}
		if made && !needed {
			m.errorf("saved again, although nothing changed")
		}
		if !maps.Equal(yes, want.approved) {
			m.errorf("approved: %v, want %v", yes, want.approved)
		}
		s.saved, s.last, s.backedUp = want.state, want.state, false
	case !stopped:
		m.errorf("nothing was saved, want %v", want.state)
	default:
		if !s.isLate(s.saved, got) {
			m.errorf("half a save: %v\nwant %v\nor %v", got, s.saved, want.state)
		}
		if !maps.Equal(yes, s.approved) && !maps.Equal(yes, want.approved) {
			m.errorf("approved: %v, want %v or %v", yes, s.approved, want.approved)
		}
		s.saved, s.backedUp = got, s.backedUp || backups
	}
	s.approved = yes
	m.settle(s)
}

// checkReport compares what a save says it did with what it should have done.
func (m *model) checkReport(r engine.Report, want saveOutcome, made bool) {
	if r.Made != made || string(r.Commit) != headOf(m.t, m.w) {
		m.errorf("reports the save %s (made: %v), but the store is at %s (made: %v)", r.Commit, r.Made, headOf(m.t, m.w), made)
	}
	for _, c := range []struct {
		what      string
		got, want []string
	}{{"new", r.Result.New, want.added}, {"changed", r.Result.Changed, want.changed}, {"deleted", r.Result.Deleted, want.removed}} {
		if !slices.Equal(c.got, c.want) {
			m.errorf("reports as %s: %q, want %q", c.what, c.got, c.want)
		}
	}
	if !maps.Equal(r.Result.Held, want.held) || len(r.Result.Skipped) != 0 || len(r.Visible)+len(r.InGit) != 0 {
		m.errorf("reports as held: %v, want %v; skipped: %v; visible: %q; in git: %q", r.Result.Held, want.held, r.Result.Skipped, r.Visible, r.InGit)
	}
}

// isLate reports whether got is from, maybe with late edits of earlier restores, which
// every command saves first.
func (s *side) isLate(from, got state) bool {
	got.files = maps.Clone(got.files)
	for _, r := range s.replaced {
		if old, there := from.files[r.path]; r.late && got.files[r.path] == r.content {
			if delete(got.files, r.path); there {
				got.files[r.path] = old
			}
		}
	}
	return got.equal(from)
}

// settle checks what has to be true after every command, stopped or not.
func (m *model) settle(s *side) {
	last := ""
	for _, l := range m.log("main") {
		if l.key == s.Key && l.verb != "backup" {
			last = l.id
			break
		}
	}
	if got := m.stateAt(s, last); !got.equal(s.last) {
		m.errorf("the last save is %v\nwant %v", got, s.last)
	}
	m.remember(s)
	if s.Folder != m.w.Git {
		return
	}
	for _, p := range testkit.WouldAdd(m.t, s.Root) {
		if anyAbove(p, s.saved.tracked) || p == ".ignore" {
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
		onDisk := slices.Contains(disk, r.content)
		if !slices.Contains(commits[r.path], r.content) && (!r.late || !onDisk) {
			m.errorf("%s: %q was replaced and is in no save", r.path, r.content)
		}
		if m.w.Now.Before(r.until) && !onDisk {
			m.errorf("%s: the copy of %q is gone before a day is over", r.path, r.content)
		}
	}
}

func (m *model) tracking(s *side, st step) {
	there := slices.ContainsFunc(slices.Collect(maps.Keys(s.disk)), func(p string) bool { return below(p, st.path) })
	tracked, except := s.saved.tracked, s.saved.except
	is := s.saved.covers(st.path)
	if st.do == "track" && (is || !there || !slices.Contains(roots[st.in], st.path) && !slices.Contains(except, st.path)) ||
		st.do == "untrack" && !is {
		return // nothing to do, or refused, which other tests check
	}
	switch {
	case st.do == "track" && slices.Contains(except, st.path):
		except = without(except, st.path)
	case st.do == "track":
		// What was tracked inside the folder is now tracked with it.
		tracked = append(slices.DeleteFunc(slices.Clone(tracked), func(p string) bool { return below(p, st.path) }), st.path)
	case slices.Contains(tracked, st.path):
		tracked = without(tracked, st.path)
		except = slices.DeleteFunc(slices.Clone(except), func(p string) bool { return below(p, st.path) })
	default:
		except = append(slices.Clone(except), st.path)
	}
	m.saving(s, s.after(tracked, except, false), func(e *engine.Engine) (engine.Report, error) {
		full := filepath.Join(s.Root, st.path)
		if st.do == "track" {
			return e.Track([]string{full}) //nolint:wrapcheck // a test
		}
		return e.Untrack(full) //nolint:wrapcheck // a test
	})
}

// restoreOutcome is what a restore should come to.
type restoreOutcome struct {
	possible bool
	disk     files
	backup   state
	restored []string
	over     []replaced
	unsaved  map[string]capture.Reason
}

// restoreCommand returns the restore a step stands for, and what it should come to.
func (m *model) restoreCommand(s *side, st step) (req engine.RestoreRequest, want restoreOutcome) {
	source := s.last
	if st.do != "missing" {
		req.Paths = []string{st.path}
	}
	if st.do == "restore-version" {
		v := s.versions[st.n%len(s.versions)]
		source, req.Version = v.state, v.id
	}

	want = restoreOutcome{possible: st.do == "missing", disk: maps.Clone(s.disk), unsaved: map[string]capture.Reason{}}
	now := s.saved
	if st.do != "missing" {
		now = trackedAgain(s.saved, st.path, source)
		if anyAbove(st.path, now.except) {
			return req, want // refused
		}
	}
	now.files = maps.Clone(s.saved.files)
	for p, c := range source.files {
		is, there := s.disk[p]
		switch {
		case st.do == "missing" && (there || !now.covers(p)), st.do != "missing" && !below(p, st.path):
			continue
		case anyAbove(p, now.except), there && is == c:
			want.possible = true // stays: it is untracked, or already the same
			continue
		case there && secret(p) && !s.approved[p]:
			want.unsaved[p] = capture.LikelySecret
			want.possible = true
			continue
		case there:
			want.over = append(want.over, replaced{path: p, content: is, until: m.w.Now.Add(24 * time.Hour)})
			now.files[p] = is
		}
		want.possible = true
		want.disk[p] = c
		want.restored = append(want.restored, p)
	}
	slices.Sort(want.restored)
	if want.backup = now; len(want.restored)+len(want.unsaved) == 0 {
		want.backup = s.saved // nothing to do
	}
	return req, want
}

// trackedAgain returns now with a path tracked as it was then.
func trackedAgain(now state, path string, then state) state {
	now.except = without(now.except, path)
	for _, t := range then.tracked {
		if below(path, t) {
			t = path
		}
		if below(t, path) && !anyAbove(t, now.tracked) {
			now.tracked = append(slices.DeleteFunc(slices.Clone(now.tracked), func(old string) bool { return below(old, t) }), t)
		}
	}
	return now
}

func (m *model) restoring(s *side, st step) {
	req, want := m.restoreCommand(s, st)
	head := headOf(m.t, m.w)
	e := m.w.Engine()
	var r engine.RestoreReport
	stopped, err := m.command(e, func() (err error) {
		r, err = e.Restore(m.w.Project(e, s.Folder), req)
		return err //nolint:wrapcheck // a test
	})
	if !want.possible {
		if err == nil && !stopped {
			m.errorf("restored a path that is not in the version, or in an untracked folder")
		}
		want.backup = s.saved
	} else if err != nil {
		m.errorf("%v", err)
	}
	finished := !stopped && err == nil
	m.checkRemote(finished, r.Push)

	got := s.files()
	for p := range want.disk {
		c, there := got[p]
		if old, was := s.disk[p]; c != want.disk[p] && (!stopped || c != old || there != was) {
			m.errorf("%s is %q, want %q", p, c, want.disk[p])
		}
	}
	for p, c := range got {
		if _, known := want.disk[p]; !known {
			m.errorf("%s appeared, %q", p, c)
		}
	}
	for _, o := range want.over {
		if got[o.path] != o.content {
			s.replaced = append(s.replaced, o)
		}
	}
	if finished && (len(r.Late) != 0 || !slices.Equal(r.Restored, want.restored) || !maps.Equal(r.Unsaved, want.unsaved)) {
		m.errorf("reports as restored: %q, want %q; not saved: %v, want %v; late: %q", r.Restored, want.restored, r.Unsaved, want.unsaved, r.Late)
	}
	s.disk = got
	m.backedUp(s, want, head, stopped)
}

// backedUp compares what a restore saved.
func (m *model) backedUp(s *side, want restoreOutcome, head string, stopped bool) {
	verbs := m.verbsSince(s, head)
	if slices.ContainsFunc(verbs, func(v string) bool { return v != "backup" }) {
		m.errorf("a restore saved as %q", verbs)
	}
	saved := m.branch(s)
	if !s.isLate(want.backup, saved) && (!stopped || !s.isLate(s.saved, saved)) {
		m.errorf("saved %v\nwant %v", saved, want.backup)
	}
	// While a missing secret is being put back, its approval does not count.
	yes := m.answers(s)
	for p := range s.approved {
		if !yes[p] && (!stopped || !slices.Contains(want.restored, p)) {
			m.errorf("the approval of %s is gone", p)
		}
	}
	for p := range yes {
		if !s.approved[p] {
			m.errorf("nobody approved %s", p)
		}
	}
	s.saved, s.approved, s.backedUp = saved, yes, s.backedUp || len(verbs) > 0
	m.settle(s)
}

// lateEdit restores while an editor writes a file at one of the steps. What the
// restore replaces is seen by looking at the files at every step.
func (m *model) lateEdit(s *side, st step) {
	target := st.path
	if slices.Contains(roots[st.in], target) && target != "AGENTS.md" {
		target = pool[st.in][1]
	}
	req, want := m.restoreCommand(s, st)
	m.count++
	late := fmt.Sprintf("late %d", m.count)
	head := headOf(m.t, m.w)
	before, was := s.disk, s.disk
	look := func() {
		now := s.files()
		for p, c := range was {
			switch is, there := now[p]; {
			case !there:
				m.errorf("%s is gone for a moment", p)
			case is != c:
				s.replaced = append(s.replaced, replaced{path: p, content: c, until: m.w.Now.Add(24 * time.Hour), late: c == late})
			}
		}
		was = now
	}
	n := st.n % 25
	e := m.w.Engine()
	e.Step = func(string) error {
		look()
		if n--; n == -1 {
			s.Write(target, late)
			was[target] = late
		}
		return nil
	}
	m.stop = -1
	r, err := e.Restore(m.w.Project(e, s.Folder), req) // may refuse
	look()
	m.checkRemote(err == nil, r.Push)
	s.disk = was
	for p, c := range was {
		if old, there := before[p]; p != target && c != want.disk[p] && (err == nil || !there || c != old) {
			m.errorf("%s is %q, want %q (Restore = %v)", p, c, want.disk[p], err)
		}
	}
	m.savedLate(s, want, head, target, []string{before[target], late})
}

// savedLate compares what a restore saved while an editor wrote target. It may save
// the edit instead of, or after, what was there before.
func (m *model) savedLate(s *side, want restoreOutcome, head, target string, wrote []string) {
	saved, yes := m.branch(s), m.answers(s)
	without := func(st state) state {
		st.files = maps.Clone(st.files)
		delete(st.files, target)
		return st
	}
	got, there := saved.files[target]
	old, wasThere := s.saved.files[target]
	if there != wasThere && !there || got != old && !slices.Contains(wrote, got) {
		m.errorf("saved %s as %q, want %q or one of %q", target, got, old, wrote)
	}
	if g := without(saved); !s.isLate(without(s.saved), g) && !s.isLate(without(want.backup), g) {
		m.errorf("saved %v\nwant %v\nor %v", saved, s.saved, want.backup)
	}
	for p := range yes {
		if !s.approved[p] {
			m.errorf("nobody approved %s", p)
		}
	}
	verbs := m.verbsSince(s, head)
	if slices.ContainsFunc(verbs, func(v string) bool { return v != "backup" }) {
		m.errorf("a restore saved as %q", verbs)
	}
	s.saved, s.approved, s.backedUp = saved, yes, s.backedUp || len(verbs) > 0
	m.settle(s)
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
