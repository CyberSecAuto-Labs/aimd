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
	"time"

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
	ErrKept      = errors.New("aimd keeps it")
	ErrMoved     = errors.New("the folder was moved or replaced meanwhile")
	ErrOtherDisk = errors.New("on another disk, so aimd cannot replace files there safely")
)

// SizeLimit is the biggest file aimd saves. GitHub refuses files over 100 MB, and
// one such file would block every later push.
const SizeLimit = 50 << 20

// PlainStaging is the folder that holds prepared and displaced files in a project
// without Git. Git projects use a folder inside .git, which Git never looks at.
const PlainStaging = ".aimd-restore"

const gitStaging = "aimd"

// Dir is a project folder, held open together with its git folder. Every file is
// reached through those handles and no symlink is followed, so that another folder
// put in their place cannot be touched.
type Dir struct {
	// Step runs before each effect on disk. Tests stop or interfere there.
	Step func(name string) error
	// Guard runs right before a file is put into the project. An error stops that.
	Guard func(rel string) error
	// Now is the clock, time.Now if nil.
	Now func() time.Time

	path     string
	root     *os.File
	git      *os.File // nil outside Git
	staged   bool     // this Dir used the staging folder
	exchange func(fromDir int, from string, toDir int, to string) error
	diskOf   func(*os.File) (disk, error)
}

// Open opens a project folder. gitDir is the folder with the repository's own files,
// which linked worktrees share, or "" outside Git.
func Open(path, gitDir string) (*Dir, error) {
	d := &Dir{path: path, exchange: exchange, diskOf: diskOf}
	var err error
	if d.root, err = openPath(path); err != nil {
		return nil, err
	}
	if gitDir != "" {
		if d.git, err = openPath(gitDir); err != nil {
			_ = d.root.Close()
			return nil, err
		}
	}
	return d, nil
}

func openPath(path string) (*os.File, error) {
	fd, err := openat(unix.AT_FDCWD, path, unix.O_DIRECTORY, 0)
	if err != nil {
		return nil, fmt.Errorf("opening %s: %w", path, err)
	}
	return os.NewFile(uintptr(fd), path), nil
}

// Close releases the folder.
func (d *Dir) Close() error {
	base, name := d.stagePlace()
	if d.staged {
		// Only succeeds for an empty folder.
		_ = unix.Unlinkat(int(base.Fd()), name, unix.AT_REMOVEDIR)
	}
	if d.git != nil {
		_ = d.git.Close()
	}
	if err := d.root.Close(); err != nil {
		return fmt.Errorf("closing %s: %w", d.path, err)
	}
	return nil
}

// InGit reports whether the project is a Git repository.
func (d *Dir) InGit() bool { return d.git != nil }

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

func (d *Dir) now() time.Time {
	if d.Now == nil {
		return time.Now()
	}
	return d.Now()
}

// stagePlace returns the folder that contains the staging folder, and its name there.
func (d *Dir) stagePlace() (*os.File, string) {
	if d.git != nil {
		return d.git, gitStaging
	}
	return d.root, PlainStaging
}

// openStage opens the staging folder. Without create, a missing one is an error. Only
// what may change it lets Close remove it: another aimd may be about to use it.
func (d *Dir) openStage(create bool) (*os.File, error) {
	base, name := d.stagePlace()
	if create {
		if err := makeFolder(base, name, 0o700); err != nil {
			return nil, err
		}
	}
	stage, err := openFolder(base, name)
	if err != nil {
		return nil, err
	}
	d.staged = d.staged || create
	return stage, nil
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

// makeFolder creates a folder inside dir, unless it exists.
func makeFolder(dir *os.File, name string, mode uint32) error {
	err := unix.Mkdirat(int(dir.Fd()), name, mode)
	if errors.Is(err, unix.EEXIST) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("creating %s: %w", filepath.Join(dir.Name(), name), err)
	}
	return flushFolder(dir)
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
			if err := makeFolder(at, name, 0o700); err != nil {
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

// stillAt returns ErrMoved unless rel is still inside the folder held as parent. A
// file put into a renamed folder would not be covered by the rules that hide it.
func (d *Dir) stillAt(rel string, parent *os.File) error {
	now, _, err := d.openParent(rel, false)
	if err != nil {
		return fmt.Errorf("%s: %w: %w", rel, ErrMoved, err)
	}
	defer func() { _ = now.Close() }()
	same, err := sameFile(now, parent)
	if err != nil {
		return err
	}
	if !same {
		return fmt.Errorf("%s: %w", rel, ErrMoved)
	}
	return nil
}

func sameFile(a, b *os.File) (bool, error) {
	x, err := stat(a)
	if err != nil {
		return false, err
	}
	y, err := stat(b)
	if err != nil {
		return false, err
	}
	return x.Dev == y.Dev && x.Ino == y.Ino, nil
}

// flush writes a file to disk.
func flush(f *os.File) error {
	if err := f.Sync(); err != nil {
		return fmt.Errorf("flushing %s: %w", f.Name(), err)
	}
	return nil
}

// flushFolder writes a folder's list of names to disk.
func flushFolder(f *os.File) error {
	err := f.Sync()
	if errors.Is(err, unix.EINVAL) || errors.Is(err, unix.ENOTSUP) {
		// Some file systems cannot flush a single folder, so flush everything.
		err = flushDisk(f)
	}
	if err != nil {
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
