package cmd

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/CyberSecAuto-Labs/aimd/internal/home"
)

// resolveGlobals runs the step every command starts with, from clean flags.
func resolveGlobals(t *testing.T) {
	t.Helper()
	oldStore, oldMachine := storePath, machine
	t.Cleanup(func() { storePath, machine = oldStore, oldMachine })
	storePath, machine = "", ""
	if err := rootCmd.PersistentPreRunE(rootCmd, nil); err != nil {
		t.Fatal(err)
	}
}

func TestCommandsUseAimdHomeAndTheSavedMachineName(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "elsewhere")
	t.Setenv("AIMD_HOME", dir)
	if err := (&home.Config{Remote: "r", MachineName: "laptop"}).Save(dir); err != nil {
		t.Fatal(err)
	}
	resolveGlobals(t)
	if want := filepath.Join(dir, "store"); storePath != want {
		t.Errorf("store = %q, want %q", storePath, want)
	}
	if machine != "laptop" {
		t.Errorf("machine = %q, want the name saved at init", machine)
	}
}

func TestTightenPrivateDirsFollowsAimdHome(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "elsewhere")
	t.Setenv("AIMD_HOME", dir)
	store := filepath.Join(dir, "store")
	if err := os.MkdirAll(store, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := tightenPrivateDirs(store); err != nil {
		t.Fatal(err)
	}
	for _, d := range []string{dir, store} {
		fi, err := os.Stat(d)
		if err != nil {
			t.Fatal(err)
		}
		if fi.Mode().Perm() != 0o700 {
			t.Errorf("%s is %o, want 700", d, fi.Mode().Perm())
		}
	}
}
