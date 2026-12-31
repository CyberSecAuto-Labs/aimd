// Package projfs is the only code that writes to project folders. It never
// overwrites a file: new content is swapped with the current file in one step, and
// what was displaced is kept until its exact content is known to be saved.
package projfs

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"golang.org/x/sys/unix"

	"github.com/CyberSecAuto-Labs/aimd/internal/history"
)

// Errors that callers act on.
var (
	ErrChanging  = errors.New("the file keeps changing")
	ErrTooBig    = errors.New("the file is too big")
	ErrNotFile   = errors.New("not an ordinary file")
	ErrNotFolder = errors.New("not an ordinary folder")
	ErrExists    = errors.New("a file is already there")
	ErrTooSoon   = errors.New("replaced less than a day ago")
)

// SizeLimit is the biggest file aimd saves. GitHub refuses files over 100 MB, and
// one such file would block every later push.
const SizeLimit = 50 << 20

// PlainStaging is the folder that holds prepared and displaced files in a project
// without Git. Git projects use a folder inside .git, which Git never looks at.
const PlainStaging = ".aimd-restore"

const gitStaging = "aimd"

// Dir is a project folder, held open. Every file is reached through that handle and
// no symlink is followed, so that another folder put in its place cannot be touched.
type Dir struct {
	// Step runs before each effect on disk. Tests stop or interfere there.
	Step func(name string) error

	path     string
	gitDir   string
	root     *os.File
	exchange func(fromDir int, from string, toDir int, to string) error
}

// Open opens a project folder. gitDir is its git folder, or "" outside Git.
func Open(path, gitDir string) (*Dir, error) {
	fd, err := openat(unix.AT_FDCWD, path, unix.O_DIRECTORY, 0)
	if err != nil {
		return nil, fmt.Errorf("opening %s: %w", path, err)
	}
	return &Dir{path: path, gitDir: gitDir, root: os.NewFile(uintptr(fd), path), exchange: exchange}, nil
}

// Close releases the folder.
func (d *Dir) Close() error {
	// Only succeeds when nothing is kept there.
	_ = os.Remove(d.stagePath())
	if err := d.root.Close(); err != nil {
		return fmt.Errorf("closing %s: %w", d.path, err)
	}
	return nil
}

// Path returns the path the folder was opened with.
func (d *Dir) Path() string { return d.path }

// ID identifies the folder itself, whatever its path.
func (d *Dir) ID() (dev, ino uint64) {
	var st unix.Stat_t
	if err := unix.Fstat(int(d.root.Fd()), &st); err != nil {
		return 0, 0
	}
	return uint64(st.Dev), st.Ino //nolint:gosec,unconvert // the type differs between systems
}

// StillThere returns an error if the path now names another folder, or none.
func (d *Dir) StillThere() error {
	open, err := d.root.Stat()
	if err != nil {
		return fmt.Errorf("checking %s: %w", d.path, err)
	}
	now, err := os.Stat(d.path)
	if err != nil {
		return fmt.Errorf("the project folder is gone: %w", err)
	}
	if !os.SameFile(open, now) {
		return fmt.Errorf("%s is now a different folder", d.path)
	}
	return nil
}

func (d *Dir) step(name string) error {
	if d.Step == nil {
		return nil
	}
	return d.Step(name)
}

func (d *Dir) stagePath() string {
	if d.gitDir == "" {
		return filepath.Join(d.path, PlainStaging)
	}
	return filepath.Join(d.gitDir, gitStaging)
}

// openStage opens the staging folder. Without create, a missing one is an error.
func (d *Dir) openStage(create bool) (*os.File, error) {
	base, name := d.root, PlainStaging
	if d.gitDir != "" {
		fd, err := openat(unix.AT_FDCWD, d.gitDir, unix.O_DIRECTORY, 0)
		if err != nil {
			return nil, fmt.Errorf("opening %s: %w", d.gitDir, err)
		}
		base, name = os.NewFile(uintptr(fd), d.gitDir), gitStaging
		defer func() { _ = base.Close() }()
	}
	if create {
		if err := makeFolder(base, name); err != nil {
			return nil, err
		}
	}
	return openFolder(base, name)
}

// openat retries when a signal interrupts it, as os.Open does.
func openat(dir int, name string, flags int, mode uint32) (int, error) {
	for {
		fd, err := unix.Openat(dir, name, flags|unix.O_CLOEXEC, mode)
		if !errors.Is(err, unix.EINTR) {
			return fd, err //nolint:wrapcheck // callers add the path
		}
	}
}

// openFolder opens a folder directly inside dir, and nothing but a real folder.
func openFolder(dir *os.File, name string) (*os.File, error) {
	path := filepath.Join(dir.Name(), name)
	fd, err := openat(int(dir.Fd()), name, unix.O_DIRECTORY|unix.O_NOFOLLOW, 0)
	if errors.Is(err, unix.ELOOP) || errors.Is(err, unix.ENOTDIR) {
		return nil, fmt.Errorf("%s: %w", path, ErrNotFolder)
	}
	if err != nil {
		return nil, fmt.Errorf("opening %s: %w", path, err)
	}
	return os.NewFile(uintptr(fd), path), nil
}

// makeFolder creates a private folder inside dir, unless it exists.
func makeFolder(dir *os.File, name string) error {
	err := unix.Mkdirat(int(dir.Fd()), name, 0o700)
	if errors.Is(err, unix.EEXIST) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("creating %s: %w", filepath.Join(dir.Name(), name), err)
	}
	return flush(dir)
}

// openParent opens the folder that holds rel and returns it with rel's own name.
// With create, missing folders are made.
func (d *Dir) openParent(rel string, create bool) (*os.File, string, error) {
	if err := history.CheckPath(rel); err != nil {
		return nil, "", fmt.Errorf("%q: %w", rel, err)
	}
	parts := strings.Split(rel, "/")
	fd, err := openat(int(d.root.Fd()), ".", unix.O_DIRECTORY, 0)
	if err != nil {
		return nil, "", fmt.Errorf("opening %s: %w", d.path, err)
	}
	at := os.NewFile(uintptr(fd), d.path)
	for _, name := range parts[:len(parts)-1] {
		if create {
			if err := makeFolder(at, name); err != nil {
				_ = at.Close()
				return nil, "", err
			}
		}
		next, err := openFolder(at, name)
		_ = at.Close()
		if err != nil {
			return nil, "", err
		}
		at = next
	}
	return at, parts[len(parts)-1], nil
}

// flush writes a file or folder to disk.
func flush(f *os.File) error {
	// Some Linux file systems cannot flush a folder and say so with EINVAL.
	if err := f.Sync(); err != nil && !errors.Is(err, unix.EINVAL) {
		return fmt.Errorf("flushing %s: %w", f.Name(), err)
	}
	return nil
}

func lstatat(dir *os.File, name string) (unix.Stat_t, error) {
	var st unix.Stat_t
	if err := unix.Fstatat(int(dir.Fd()), name, &st, unix.AT_SYMLINK_NOFOLLOW); err != nil {
		return st, fmt.Errorf("checking %s: %w", filepath.Join(dir.Name(), name), err)
	}
	return st, nil
}
