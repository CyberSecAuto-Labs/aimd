package projfs_test

import (
	"bytes"
	"errors"
	"os"
	"path/filepath"
	"testing"

	"github.com/CyberSecAuto-Labs/aimd/internal/projfs"
)

func addLine(line string) func([]byte) ([]byte, error) {
	return func(old []byte) ([]byte, error) {
		if bytes.Contains(old, []byte(line)) {
			return old, nil
		}
		return append(bytes.Clone(old), line...), nil
	}
}

func shared(t *testing.T) (path, stage string) {
	t.Helper()
	dir := t.TempDir()
	return filepath.Join(dir, "info", "exclude"), filepath.Join(dir, "aimd")
}

func wantShared(t *testing.T, path, want string) {
	t.Helper()
	if b, err := os.ReadFile(path); err != nil || string(b) != want {
		t.Errorf("%s = %q, %v; want %q", filepath.Base(path), b, err, want)
	}
}

func TestEditShared(t *testing.T) {
	path, stage := shared(t)
	if err := projfs.EditShared(path, stage, addLine("one\n")); err != nil {
		t.Fatal(err)
	}
	wantShared(t, path, "one\n")
	if err := os.Chmod(path, 0o640); err != nil {
		t.Fatal(err)
	}
	if err := projfs.EditShared(path, stage, addLine("two\n")); err != nil {
		t.Fatal(err)
	}
	wantShared(t, path, "one\ntwo\n")
	before, err := os.Stat(path)
	if err != nil || before.Mode().Perm() != 0o640 {
		t.Errorf("mode = %v, %v", before.Mode(), err)
	}
	if err := projfs.EditShared(path, stage, addLine("two\n")); err != nil {
		t.Fatal(err)
	}
	if after, err := os.Stat(path); err != nil || !os.SameFile(before, after) {
		t.Error("an edit that changes nothing rewrote the file")
	}
	if err := projfs.EditShared(path, stage, func([]byte) ([]byte, error) { return nil, nil }); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Lstat(path); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("the file is still there: %v", err)
	}
	if err := projfs.EditShared(path, stage, func([]byte) ([]byte, error) { return nil, nil }); err != nil {
		t.Errorf("deleting nothing: %v", err)
	}
	if entries, _ := os.ReadDir(stage); len(entries) != 0 {
		t.Errorf("left behind: %v", entries)
	}
}

func TestEditSharedKeepsOtherWriter(t *testing.T) {
	for name, start := range map[string]string{"existing file": "start\n", "new file": ""} {
		t.Run(name, func(t *testing.T) {
			path, stage := shared(t)
			if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
				t.Fatal(err)
			}
			if start != "" {
				if err := os.WriteFile(path, []byte(start), 0o600); err != nil {
					t.Fatal(err)
				}
			}
			once := false
			defer projfs.SetBeforeSharedSwap(func() {
				if !once {
					once = true
					if err := os.WriteFile(path, []byte(start+"theirs\n"), 0o600); err != nil {
						t.Error(err)
					}
				}
			})()
			if err := projfs.EditShared(path, stage, addLine("ours\n")); err != nil {
				t.Fatal(err)
			}
			wantShared(t, path, start+"theirs\nours\n")
		})
	}
}

func TestEditSharedDeleteKeepsOtherWriter(t *testing.T) {
	path, stage := shared(t)
	if err := projfs.EditShared(path, stage, addLine("ours\n")); err != nil {
		t.Fatal(err)
	}
	once := false
	defer projfs.SetBeforeSharedSwap(func() {
		if !once {
			once = true
			if err := os.WriteFile(path, []byte("ours\ntheirs\n"), 0o600); err != nil {
				t.Error(err)
			}
		}
	})()
	remove := func(old []byte) ([]byte, error) {
		if rest := bytes.Replace(old, []byte("ours\n"), nil, 1); len(rest) > 0 {
			return rest, nil
		}
		return nil, nil
	}
	if err := projfs.EditShared(path, stage, remove); err != nil {
		t.Fatal(err)
	}
	wantShared(t, path, "theirs\n")
}

func TestEditSharedGivesUpWithoutLosingAnything(t *testing.T) {
	path, stage := shared(t)
	if err := projfs.EditShared(path, stage, addLine("start\n")); err != nil {
		t.Fatal(err)
	}
	n := byte('0')
	defer projfs.SetBeforeSharedSwap(func() {
		n++
		if err := os.WriteFile(path, []byte("their version "+string(n)+"\n"), 0o600); err != nil {
			t.Error(err)
		}
	})()
	if err := projfs.EditShared(path, stage, addLine("ours\n")); err == nil {
		t.Fatal("no error although another program kept writing")
	}
	var kept []byte
	for _, dir := range []string{filepath.Dir(path), stage} {
		entries, _ := os.ReadDir(dir)
		for _, e := range entries {
			b, _ := os.ReadFile(filepath.Join(dir, e.Name()))
			kept = append(kept, b...)
		}
	}
	for v := byte('1'); v <= n; v++ {
		if !bytes.Contains(kept, []byte("their version "+string(v))) {
			t.Errorf("version %c is gone; kept:\n%s", v, kept)
		}
	}
}

func TestEditSharedRefuses(t *testing.T) {
	path, stage := shared(t)
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	target := filepath.Join(t.TempDir(), "elsewhere")
	if err := os.WriteFile(target, []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(target, path); err != nil {
		t.Fatal(err)
	}
	if err := projfs.EditShared(path, stage, addLine("ours\n")); err == nil {
		t.Error("a symlink was edited")
	}
	wantShared(t, target, "x")
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	stop := errors.New("damaged")
	if err := projfs.EditShared(path, stage, func([]byte) ([]byte, error) { return nil, stop }); !errors.Is(err, stop) {
		t.Errorf("err = %v", err)
	}
}
