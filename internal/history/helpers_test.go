package history_test

import (
	"maps"
	"path/filepath"
	"testing"

	"github.com/CyberSecAuto-Labs/aimd/internal/history"
	"github.com/CyberSecAuto-Labs/aimd/internal/testkit"
)

func TestMain(m *testing.M) { testkit.Main(m) }

const key = "example.com~me~app"

func newStore(t *testing.T, remote string) *history.Store {
	t.Helper()
	s, err := history.Init(filepath.Join(t.TempDir(), "store"), remote)
	if err != nil {
		t.Fatalf("Init: %v", err)
	}
	return s
}

// tree writes the blobs of files and returns the matching tree.
func tree(t *testing.T, s *history.Store, files map[string]string) history.Tree {
	t.Helper()
	out := history.Tree{}
	for p, content := range files {
		id, err := s.WriteBlob([]byte(content))
		if err != nil {
			t.Fatalf("WriteBlob: %v", err)
		}
		out[p] = history.File{Blob: id}
	}
	return out
}

func change(t *testing.T, s *history.Store, k string, files map[string]string) history.Change {
	t.Helper()
	info := history.Info{Name: "app", RemoteURL: "https://example.com/me/app.git"}
	for p := range files {
		info.Tracked = append(info.Tracked, history.Tracked{Path: p})
	}
	return history.Change{Parent: head(t, s), Key: k, Info: info, Files: tree(t, s, files), Verb: "save", Machine: "laptop"}
}

func save(t *testing.T, s *history.Store, k string, files map[string]string) history.CommitID {
	t.Helper()
	id, made, err := s.Commit(change(t, s, k, files))
	if err != nil {
		t.Fatalf("Commit: %v", err)
	}
	if !made {
		t.Fatal("Commit made no commit")
	}
	return id
}

func push(t *testing.T, s *history.Store, want history.PushState) {
	t.Helper()
	got, err := s.Push(head(t, s))
	if err != nil {
		t.Fatalf("Push: %v", err)
	}
	if got != want {
		t.Fatalf("Push = %v, want %v (%s)", got, want, s.PushProblem())
	}
}

func head(t *testing.T, s *history.Store) history.CommitID {
	t.Helper()
	id, err := s.Head()
	if err != nil {
		t.Fatalf("Head: %v", err)
	}
	return id
}

func wantFiles(t *testing.T, repo, k string, want map[string]string) {
	t.Helper()
	if got := testkit.BranchFiles(t, repo, k); !maps.Equal(got, want) {
		t.Errorf("saved files of %s = %q, want %q", k, got, want)
	}
}
