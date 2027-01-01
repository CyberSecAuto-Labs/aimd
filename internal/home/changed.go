package home

import (
	"path/filepath"
	"time"
)

// ChangedPath is a file that changes whenever projects or tracked paths were added or
// removed, so that a running `aimd watch` can look again at once.
func ChangedPath(dir string) string { return filepath.Join(dir, "changed") }

// NoteChange changes that file.
func NoteChange(dir string) error {
	return WriteFile(ChangedPath(dir), []byte(time.Now().UTC().Format(time.RFC3339Nano)+"\n"))
}
