package home

import (
	"errors"
	"fmt"
	"os"
)

// TrimLog keeps a log small. Above limit bytes, it moves the text to path.1, in place
// of what was there, and empties the log. The file itself stays, because the system
// opened it for the service and goes on writing to it.
func TrimLog(path string, limit int64) error {
	fi, err := os.Lstat(path)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("looking at the log: %w", err)
	}
	if !fi.Mode().IsRegular() {
		return fmt.Errorf("the log %s is not an ordinary file", path)
	}
	if fi.Size() <= limit {
		return nil
	}
	old, err := os.ReadFile(path)
	if err != nil {
		return fmt.Errorf("reading the log: %w", err)
	}
	if err := WriteFile(path+".1", old); err != nil {
		return err
	}
	if err := os.Truncate(path, 0); err != nil {
		return fmt.Errorf("emptying the log: %w", err)
	}
	return nil
}
