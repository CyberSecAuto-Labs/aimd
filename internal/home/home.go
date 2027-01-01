// Package home manages the folder where aimd keeps its own files: the config,
// the local record, and by default the store.
package home

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
)

// Dir returns aimd's folder: $AIMD_HOME when it is set, otherwise ~/.aimd.
func Dir() (string, error) {
	if dir := os.Getenv("AIMD_HOME"); dir != "" {
		if !filepath.IsAbs(dir) {
			return "", fmt.Errorf("AIMD_HOME must be an absolute path, got %q", dir)
		}
		return filepath.Clean(dir), nil
	}
	user, err := os.UserHomeDir()
	if err != nil {
		return "", fmt.Errorf("finding your home folder: %w", err)
	}
	return filepath.Join(user, ".aimd"), nil
}

// Machine returns the name recorded with every save: flag when given, then the
// name chosen at init, then the hostname. A hostname can change with the network,
// so it is only the default.
func Machine(flag string) (string, error) {
	if flag != "" {
		return flag, nil
	}
	dir, err := Dir()
	if err != nil {
		return "", err
	}
	cfg, err := LoadConfig(dir)
	if err != nil && !errors.Is(err, ErrNoConfig) {
		return "", err
	}
	if cfg != nil && cfg.MachineName != "" {
		return cfg.MachineName, nil
	}
	host, err := os.Hostname()
	if err != nil {
		return "", fmt.Errorf("--machine not set and hostname detection failed: %w", err)
	}
	return host, nil
}

// WriteFile replaces path in one step with a file only the user can read, and
// flushes it to disk. Missing parent folders are created, private too.
func WriteFile(path string, data []byte) (err error) {
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return fmt.Errorf("creating %s: %w", dir, err)
	}
	tmp, err := os.CreateTemp(dir, "."+filepath.Base(path)+"-*")
	if err != nil {
		return fmt.Errorf("creating a temporary file: %w", err)
	}
	defer func() {
		if err != nil {
			_ = tmp.Close()
			_ = os.Remove(tmp.Name())
		}
	}()
	if _, err := tmp.Write(data); err != nil {
		return fmt.Errorf("writing %s: %w", path, err)
	}
	if err := tmp.Sync(); err != nil {
		return fmt.Errorf("flushing %s: %w", path, err)
	}
	if err := tmp.Close(); err != nil {
		return fmt.Errorf("closing %s: %w", path, err)
	}
	if err := os.Rename(tmp.Name(), path); err != nil {
		return fmt.Errorf("replacing %s: %w", path, err)
	}
	return syncDir(dir)
}

func syncDir(dir string) error {
	d, err := os.Open(dir)
	if err != nil {
		return fmt.Errorf("opening %s: %w", dir, err)
	}
	defer func() { _ = d.Close() }()
	if err := d.Sync(); err != nil {
		return fmt.Errorf("flushing %s: %w", dir, err)
	}
	return nil
}

// Tighten removes other users' access to aimd's folder and the store inside it, if
// they were made with wider permissions. A store kept elsewhere is left alone.
func Tighten(dir, store string) error {
	if filepath.Dir(filepath.Clean(store)) != dir {
		return nil
	}
	for _, d := range []string{dir, store} {
		fi, err := os.Stat(d)
		if errors.Is(err, os.ErrNotExist) {
			continue
		}
		if err == nil && !fi.IsDir() {
			return fmt.Errorf("%s is not a folder", d)
		}
		if err == nil && fi.Mode().Perm()&0o077 != 0 {
			err = os.Chmod(d, 0o700) //nolint:gosec // a folder needs the execute bit
		}
		if err != nil {
			return fmt.Errorf("making %s private: %w", d, err)
		}
	}
	return nil
}

// Remove deletes a file of aimd. It may be gone already.
func Remove(path string) error {
	if err := os.Remove(path); err != nil && !errors.Is(err, os.ErrNotExist) {
		return fmt.Errorf("removing %s: %w", path, err)
	}
	return nil
}
