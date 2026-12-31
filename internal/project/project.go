package project

import "errors"

// Info holds the detected git project information.
type Info struct {
	// Root is the absolute path to the git repository root.
	Root string
	// RemoteURL is the URL of the "origin" remote, or empty if no remote exists.
	// Credentials are removed, so it is safe to store and print.
	RemoteURL string
	// Key is the filesystem-safe identifier derived from RemoteURL or Root.
	Key string
	// GitDir is the folder with the repository's own files, such as info/exclude.
	// Linked worktrees share it. Only At sets it.
	GitDir string
}

// ErrNoRemote is returned by FetchRemoteURL when the repository has no "origin" remote.
var ErrNoRemote = errors.New("no remote named 'origin'")
