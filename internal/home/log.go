package home

import (
	"errors"
	"fmt"
	"io"
	"os"
	"syscall"
)

// TrimLog keeps a log small. Above limit bytes, it moves the text to path.1, in place
// of what was there, and empties the log. out is the log as the system opened it for
// this process. It goes on writing there, so the file itself has to stay. Anything else
// at path is left alone.
func TrimLog(out *os.File, path string, limit int64) (err error) {
	// What was checked must be what is emptied, so all of it goes through one open file.
	f, err := os.OpenFile(path, os.O_RDWR|syscall.O_NOFOLLOW, 0)
	if err != nil {
		return fmt.Errorf("opening the log: %w", err)
	}
	defer func() { err = errors.Join(err, f.Close()) }()
	mine, err1 := out.Stat()
	fi, err2 := f.Stat()
	if err := errors.Join(err1, err2); err != nil {
		return fmt.Errorf("looking at the log: %w", err)
	}
	if !fi.Mode().IsRegular() || !os.SameFile(mine, fi) {
		return fmt.Errorf("%s is not the file this is written to", path)
	}
	if fi.Mode().Perm()&0o077 != 0 {
		if err := f.Chmod(0o600); err != nil {
			return fmt.Errorf("making the log private: %w", err)
		}
	}
	if fi.Size() <= limit {
		return nil
	}
	old, err := io.ReadAll(f)
	if err != nil {
		return fmt.Errorf("reading the log: %w", err)
	}
	if err := WriteFile(path+".1", old); err != nil {
		return err
	}
	if err := f.Truncate(0); err != nil {
		return fmt.Errorf("emptying the log: %w", err)
	}
	return nil
}
