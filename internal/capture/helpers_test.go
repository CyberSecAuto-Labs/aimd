package capture_test

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/CyberSecAuto-Labs/aimd/internal/capture"
	"github.com/CyberSecAuto-Labs/aimd/internal/history"
	"github.com/CyberSecAuto-Labs/aimd/internal/home"
	"github.com/CyberSecAuto-Labs/aimd/internal/projfs"
	"github.com/CyberSecAuto-Labs/aimd/internal/testkit"
)

func TestMain(m *testing.M) { testkit.Main(m) }

// answers is an Asker with prepared answers that remembers the questions.
type answers struct {
	secret    map[string]bool // path to answer; missing means unanswered
	deletions *bool
	asked     []string
}

func (a *answers) Secret(path string) (save, answered bool) {
	a.asked = append(a.asked, "secret "+path)
	save, answered = a.secret[path]
	return save, answered
}

func (a *answers) Deletions(paths []string) (record, answered bool) {
	a.asked = append(a.asked, "deletions "+strings.Join(paths, " "))
	if a.deletions == nil {
		return false, false
	}
	return *a.deletions, true
}

func yes() *bool { b := true; return &b }
func no() *bool  { b := false; return &b }

// project is a folder that is scanned again and again, each time from the state
// the last scan returned.
type project struct {
	t       *testing.T
	root    string
	info    history.Info
	last    history.Tree
	known   map[string]home.Answer
	blobs   map[history.BlobID]string
	step    func(string) error
	onRead  func() // runs whenever a file is read
	written []string
}

func newProject(t *testing.T, tracked ...string) *project {
	p := &project{t: t, root: t.TempDir(), last: history.Tree{}, blobs: map[history.BlobID]string{}}
	for _, path := range tracked {
		p.info.Tracked = append(p.info.Tracked, history.Tracked{Path: strings.TrimSuffix(path, "/"), Dir: strings.HasSuffix(path, "/")})
	}
	return p
}

func (p *project) path(rel string) string { return filepath.Join(p.root, rel) }

func (p *project) write(files ...string) {
	p.t.Helper()
	for _, f := range files {
		rel, content, ok := strings.Cut(f, "=")
		if !ok {
			content = "content of " + rel
		}
		if err := os.MkdirAll(filepath.Dir(p.path(rel)), 0o755); err != nil {
			p.t.Fatal(err)
		}
		if err := os.WriteFile(p.path(rel), []byte(content), 0o600); err != nil {
			p.t.Fatal(err)
		}
	}
}

func (p *project) remove(rels ...string) {
	p.t.Helper()
	for _, rel := range rels {
		if err := os.RemoveAll(p.path(rel)); err != nil {
			p.t.Fatal(err)
		}
	}
}

func (p *project) move(from, to string) {
	p.t.Helper()
	if err := os.MkdirAll(filepath.Dir(p.path(to)), 0o755); err != nil {
		p.t.Fatal(err)
	}
	if err := os.Rename(p.path(from), p.path(to)); err != nil {
		p.t.Fatal(err)
	}
}

func blobID(b []byte) history.BlobID {
	sum := sha256.Sum256(b)
	return history.BlobID(hex.EncodeToString(sum[:]))
}

// scan runs Scan without taking over its result.
func (p *project) scan(ask capture.Asker) capture.Result {
	p.t.Helper()
	d, err := projfs.Open(p.root, "")
	if err != nil {
		p.t.Fatal(err)
	}
	defer func() { _ = d.Close() }()
	d.Step = func(name string) error {
		if name == "read" && p.onRead != nil {
			p.onRead()
		}
		return nil
	}
	r, err := capture.Scan(capture.Input{
		Dir: d, Info: p.info, Last: p.last, Answers: p.known, Ask: ask, Step: p.step,
		Write: func(b []byte) (history.BlobID, error) {
			id := blobID(b)
			p.blobs[id] = string(b)
			p.written = append(p.written, string(b))
			return id, nil
		},
	})
	if err != nil {
		p.t.Fatalf("Scan: %v", err)
	}
	return r
}

// save scans and takes the result over, as a commit would.
func (p *project) save(ask capture.Asker) capture.Result {
	p.t.Helper()
	r := p.scan(ask)
	p.last, p.known = r.Files, r.Answers
	return r
}

// want checks the saved files, given as "path=content", or "path" for the default.
func (p *project) want(tree history.Tree, files ...string) {
	p.t.Helper()
	var got, want []string
	for rel, f := range tree {
		got = append(got, rel+"="+p.blobs[f.Blob])
	}
	for _, f := range files {
		if !strings.Contains(f, "=") {
			f += "=content of " + f
		}
		want = append(want, f)
	}
	slices.Sort(got)
	slices.Sort(want)
	if !slices.Equal(got, want) {
		p.t.Errorf("saved files = %q\nwant %q", got, want)
	}
}

func wantReasons(t *testing.T, what string, got map[string]capture.Reason, want map[string]capture.Reason) {
	t.Helper()
	for p, r := range want {
		if g, ok := got[p]; !ok || g != r {
			t.Errorf("%s[%q] = %v (present: %v), want %v", what, p, g, ok, r)
		}
	}
	for p, r := range got {
		if _, ok := want[p]; !ok {
			t.Errorf("%s has %q (%v)", what, p, r)
		}
	}
}

func wantAsked(t *testing.T, a *answers, want ...string) {
	t.Helper()
	if !slices.Equal(a.asked, want) {
		t.Errorf("asked %q, want %q", a.asked, want)
	}
}

type reasons = map[string]capture.Reason

var errStop = errors.New("stop")
