package home

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
)

// ErrNoConfig is returned by LoadConfig before `aimd init` has run.
var ErrNoConfig = errors.New("aimd is not set up yet")

// Config is what `aimd init` settles.
type Config struct {
	Remote      string `json:"remote"`
	MachineName string `json:"machineName"`
}

func configPath(dir string) string { return filepath.Join(dir, "config") }

// LoadConfig reads the config from aimd's folder.
func LoadConfig(dir string) (*Config, error) {
	data, err := os.ReadFile(configPath(dir))
	if errors.Is(err, os.ErrNotExist) {
		return nil, ErrNoConfig
	}
	if err != nil {
		return nil, fmt.Errorf("reading the aimd config: %w", err)
	}
	var c Config
	if err := json.Unmarshal(data, &c); err != nil {
		return nil, fmt.Errorf("reading %s: %w", configPath(dir), err)
	}
	return &c, nil
}

// Save writes the config to aimd's folder.
func (c *Config) Save(dir string) error {
	data, err := json.MarshalIndent(c, "", "  ")
	if err != nil {
		return fmt.Errorf("encoding the aimd config: %w", err)
	}
	return WriteFile(configPath(dir), append(data, '\n'))
}
