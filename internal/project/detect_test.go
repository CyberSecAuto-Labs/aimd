package project_test

import (
	"strings"
	"testing"

	"github.com/CyberSecAuto-Labs/aimd/internal/project"
)

func TestAtDescribesTheRemote(t *testing.T) {
	t.Parallel()
	repo := t.TempDir()
	git(t, "init", repo)

	info, err := project.At(repo)
	if err != nil {
		t.Fatal(err)
	}
	if info.RemoteURL != "" || !strings.HasPrefix(info.Key, "local~") {
		t.Errorf("without a remote: %+v, want a key from the path", info)
	}

	git(t, "-C", repo, "remote", "add", "origin", "https://user:token@example.com/me/app.git")
	if info, err = project.At(repo); err != nil {
		t.Fatal(err)
	}
	if info.RemoteURL != "https://example.com/me/app.git" || info.Key != "example.com~me~app" {
		t.Errorf("with a remote: %+v, want no credentials", info)
	}
}
