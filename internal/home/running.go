package home

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
)

// Running is written by the background service once it is ready.
type Running struct {
	PID     int    `json:"pid"`
	Version string `json:"version"`
	// Problem is why it cannot save anything at the moment.
	Problem string `json:"problem,omitempty"`
	// Unsaved is why its last save failed, once it has ended.
	Unsaved string `json:"unsaved,omitempty"`
}

func runningPath(dir string) string { return filepath.Join(dir, "service.json") }

// LoadRunning returns what the service wrote last, which may not run any more.
func LoadRunning(dir string) (r Running, err error) {
	data, err := os.ReadFile(runningPath(dir))
	if errors.Is(err, os.ErrNotExist) {
		return r, nil
	}
	if err == nil {
		err = json.Unmarshal(data, &r)
	}
	if err != nil {
		return r, fmt.Errorf("reading what the service says: %w", err)
	}
	return r, nil
}

// Save writes it to aimd's folder.
func (r Running) Save(dir string) error {
	data, err := json.Marshal(r)
	if err != nil {
		return fmt.Errorf("encoding what the service says: %w", err)
	}
	return WriteFile(runningPath(dir), append(data, '\n'))
}

// ForgetRunning removes it.
func ForgetRunning(dir string) error { return Remove(runningPath(dir)) }
