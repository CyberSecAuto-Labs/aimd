// Package config manages the machine-level aimd configuration file at ~/.aimd/config.
package config

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"

	"github.com/CyberSecAuto-Labs/aimd/internal/home"
)

// ErrNotFound is returned by Load when the config file does not exist.
var ErrNotFound = errors.New("config file not found")

// Config holds the machine-level aimd settings.
type Config struct {
	Remote      string `json:"remote"`
	MachineName string `json:"machineName"`
	LinkMode    string `json:"linkMode"`
}

// DefaultPath returns the config file path inside aimd's folder.
func DefaultPath() (string, error) {
	dir, err := home.Dir()
	if err != nil {
		return "", err //nolint:wrapcheck // already says what failed
	}
	return filepath.Join(dir, "config"), nil
}

// Load reads config from the given path.
// Returns ErrNotFound if the file does not exist.
func Load(path string) (*Config, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		if os.IsNotExist(err) {
			return nil, ErrNotFound
		}
		return nil, fmt.Errorf("reading config file: %w", err)
	}

	var cfg Config
	if err := json.Unmarshal(data, &cfg); err != nil {
		return nil, fmt.Errorf("parsing config file: %w", err)
	}
	return &cfg, nil
}

// Save writes config to the given path in one step, creating parent folders if
// needed.
func Save(path string, cfg *Config) error {
	data, err := json.MarshalIndent(cfg, "", "  ")
	if err != nil {
		return fmt.Errorf("encoding config: %w", err)
	}
	return home.WriteFile(path, append(data, '\n')) //nolint:wrapcheck // already says what failed
}
