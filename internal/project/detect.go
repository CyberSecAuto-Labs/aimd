package project

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/CyberSecAuto-Labs/aimd/internal/gitcmd"
	"github.com/CyberSecAuto-Labs/aimd/internal/redact"
)

// DetectRoot runs `git rev-parse --show-toplevel` and returns the absolute
// path to the git repository root. It returns a user-friendly error when
// the current directory is not inside a git repository.
func DetectRoot() (string, error) { return detectRootAt(".") }

func detectRootAt(dir string) (string, error) {
	out, err := gitcmd.Command("-C", dir, "rev-parse", "--show-toplevel").Output()
	if err != nil {
		return "", fmt.Errorf("not a git repository: run this command from inside a git project")
	}
	return strings.TrimSpace(string(out)), nil
}

// FetchRemoteURL runs `git remote get-url origin` and returns the URL of the
// "origin" remote. It returns ErrNoRemote when no remote named "origin" is
// configured.
func FetchRemoteURL() (string, error) { return fetchRemoteURLAt(".") }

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

// Detect composes DetectRoot, FetchRemoteURL, and key derivation into a single
// call that returns a fully populated *Info. When the repository has no remote,
// the key falls back to DeriveKeyFromPath and RemoteURL is left empty.
func Detect() (*Info, error) {
	root, err := DetectRoot()
	if err != nil {
		return nil, err
	}
	return detectWithRoot(root)
}

// detectWithRoot is the inner implementation of Detect, separated so the
// nilerr linter does not flag the intentional ErrNoRemote handling.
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

// VerifyCheckout returns an error unless path is the root of a checkout of the
// project identified by key. Recorded checkout paths live in the synced registry,
// where another machine can change them, so they must be confirmed against the
// local disk before anything is written there.
func VerifyCheckout(path, key string) error {
	notCheckout := func(why string) error {
		return fmt.Errorf("%s is not a checkout of this project (%s)", path, why)
	}
	if !filepath.IsAbs(path) {
		return notCheckout("the path is not absolute")
	}
	root, err := detectRootAt(path)
	if err != nil {
		return notCheckout("no git repository there")
	}
	if !sameDir(root, path) {
		return notCheckout("it is a subfolder of the repository at " + root)
	}
	info, err := detectWithRoot(root)
	if err != nil {
		return err
	}
	if info.Key != key {
		return notCheckout("it belongs to " + info.Key)
	}
	return nil
}

func sameDir(a, b string) bool {
	fa, errA := os.Stat(a)
	fb, errB := os.Stat(b)
	return errA == nil && errB == nil && os.SameFile(fa, fb)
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
