package project

import (
	"errors"
	"fmt"
	"path/filepath"
	"strings"

	"github.com/CyberSecAuto-Labs/aimd/internal/gitcmd"
	"github.com/CyberSecAuto-Labs/aimd/internal/redact"
)

// fetchRemoteURLAt returns the URL of the remote "origin", or ErrNoRemote.
func fetchRemoteURLAt(dir string) (string, error) {
	out, err := gitcmd.Command("-C", dir, "remote", "get-url", "origin").Output()
	if err != nil {
		return "", ErrNoRemote
	}
	url := strings.TrimSpace(string(out))
	if url == "" {
		return "", ErrNoRemote
	}
	return url, nil
}

// detectWithRoot describes the repository at root. Without a remote, the key comes
// from the path.
func detectWithRoot(root string) (*Info, error) {
	remoteURL, err := fetchRemoteURLAt(root)
	if errors.Is(err, ErrNoRemote) {
		// No remote is expected — fall back to a path-derived key.
		key := DeriveKeyFromPath(root)
		return &Info{Root: root, Key: key}, nil
	}
	if err != nil {
		return nil, fmt.Errorf("fetching remote URL: %w", err)
	}

	key, err := DeriveKey(remoteURL)
	if err != nil {
		return nil, fmt.Errorf("deriving project key: %w", err)
	}
	return &Info{Root: root, RemoteURL: redact.URL(remoteURL), Key: key}, nil
}

// ExcludePath returns the info/exclude file git reads for the repository at root.
// In a linked worktree or a submodule .git is a file, so only git knows where the
// real one is.
func ExcludePath(root string) (string, error) {
	out, err := gitcmd.Command("-C", root, "rev-parse", "--git-path", "info/exclude").Output()
	if err != nil {
		return "", fmt.Errorf("locating the git exclude file of %s: %w", root, err)
	}
	path := strings.TrimSuffix(string(out), "\n")
	if !filepath.IsAbs(path) {
		path = filepath.Join(root, path)
	}
	return path, nil
}
