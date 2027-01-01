package home_test

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/CyberSecAuto-Labs/aimd/internal/home"
)

func TestRunning(t *testing.T) {
	dir := t.TempDir()
	if r, err := home.LoadRunning(dir); err != nil || r != (home.Running{}) {
		t.Errorf("without a service: %+v, %v", r, err)
	}
	if err := home.ForgetRunning(dir); err != nil {
		t.Errorf("forgetting nothing: %v", err)
	}
	want := home.Running{PID: 42, Version: "1.2", Unsaved: "no space"}
	if err := want.Save(dir); err != nil {
		t.Fatal(err)
	}
	if r, err := home.LoadRunning(dir); err != nil || r != want {
		t.Errorf("got %+v, %v", r, err)
	}
	if err := os.WriteFile(filepath.Join(dir, "service.json"), []byte("{"), 0o600); err != nil {
		t.Fatal(err)
	}
	if r, err := home.LoadRunning(dir); err == nil {
		t.Errorf("half a file was read as %+v", r)
	}
	if err := home.ForgetRunning(dir); err != nil {
		t.Fatal(err)
	}
	if r, err := home.LoadRunning(dir); err != nil || r != (home.Running{}) {
		t.Errorf("after forgetting: %+v, %v", r, err)
	}
}
