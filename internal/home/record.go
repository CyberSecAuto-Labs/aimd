package home

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
)

const recordFormat = 1

// Record holds what only this machine knows. It is never pushed, and nothing in
// the saved history can rebuild it.
type Record struct {
	Format   int                          `json:"format"`
	Projects map[string]Place             `json:"projects"` // by project key
	Answers  map[string]map[string]Answer `json:"answers"`  // by project key, then path
}

// Place is where a project is, and which folder that was when it was recorded, so
// that another folder put at the same path is noticed.
type Place struct {
	Path string `json:"path"`
	Dev  uint64 `json:"dev"`
	Ino  uint64 `json:"ino"`
	Git  bool   `json:"git"`
	// Unrestored means that the project was put into another folder, and that saved
	// files are still missing there. They were not deleted by anybody.
	Unrestored bool `json:"unrestored,omitempty"`
}

// Answer is the reply to "this looks like a secret, save it?".
type Answer struct {
	Save bool `json:"save"`
	// KeyBlock is the SHA-256 of the private key blocks in the file at that time,
	// empty if there were none. A different block asks again.
	KeyBlock string `json:"keyBlock,omitempty"`
}

func recordPath(dir string) string { return filepath.Join(dir, "record.json") }

// HasRecord reports whether aimd's folder has a record. Init makes one.
func HasRecord(dir string) bool {
	_, err := os.Lstat(recordPath(dir))
	return !errors.Is(err, os.ErrNotExist)
}

// NewRecord returns an empty record.
func NewRecord() *Record {
	return &Record{Format: recordFormat, Projects: map[string]Place{}, Answers: map[string]map[string]Answer{}}
}

// LoadRecord reads the record from aimd's folder. A missing file is an empty record.
func LoadRecord(dir string) (*Record, error) {
	path := recordPath(dir)
	r := &Record{}
	data, err := os.ReadFile(path)
	switch {
	case errors.Is(err, os.ErrNotExist):
		r.Format = recordFormat
	case err != nil:
		return nil, fmt.Errorf("reading the local record: %w", err)
	default:
		if err := json.Unmarshal(data, r); err != nil {
			return nil, fmt.Errorf("reading %s: %w", path, err)
		}
	}
	if r.Format > recordFormat {
		return nil, fmt.Errorf("%s was written by a newer version of aimd; upgrade aimd", path)
	}
	if r.Format < recordFormat {
		return nil, fmt.Errorf("%s has no valid format number", path)
	}
	if r.Projects == nil {
		r.Projects = map[string]Place{}
	}
	if r.Answers == nil {
		r.Answers = map[string]map[string]Answer{}
	}
	return r, nil
}

// Save writes the record to aimd's folder.
func (r *Record) Save(dir string) error {
	data, err := json.MarshalIndent(r, "", "  ")
	if err != nil {
		return fmt.Errorf("encoding the local record: %w", err)
	}
	return WriteFile(recordPath(dir), append(data, '\n'))
}
