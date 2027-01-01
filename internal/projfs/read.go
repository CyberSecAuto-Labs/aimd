package projfs

import (
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"time"

	"golang.org/x/sys/unix"
)

// Kind is the type of something in a folder.
type Kind int

// The kinds of entry.
const (
	File Kind = iota
	Folder
	Link
	Special
)

func (k Kind) String() string { return [...]string{"file", "folder", "symlink", "special file"}[k] }

// Entry is something found by List. Path is relative to the project.
type Entry struct {
	Path string
	Kind Kind
	Size int64
	Exec bool
}

// Content is a file's bytes and whether it is executable.
type Content struct {
	Bytes []byte
	Exec  bool
}

func kindOf(mode uint32) Kind {
	switch mode & unix.S_IFMT {
	case unix.S_IFREG:
		return File
	case unix.S_IFDIR:
		return Folder
	case unix.S_IFLNK:
		return Link
	default:
		return Special
	}
}

// List returns rel and everything below it. enter decides for each folder, rel
// included, whether to look inside. Folders that could not be read completely are
// returned in unreadable. A missing rel is fs.ErrNotExist.
func (d *Dir) List(rel string, enter func(Entry) bool) (found []Entry, unreadable []string, err error) {
	parent, name, err := d.openParent(rel, false)
	if errors.Is(err, fs.ErrPermission) {
		return nil, []string{rel}, nil
	}
	if err != nil {
		return nil, nil, err
	}
	defer func() { _ = parent.Close() }()
	st, err := lstatat(parent, name)
	if errors.Is(err, unix.ENOTDIR) {
		return nil, nil, fmt.Errorf("%s: %w", rel, ErrNotFolder)
	}
	if errors.Is(err, fs.ErrPermission) {
		return nil, []string{rel}, nil
	}
	if err != nil {
		return nil, nil, err
	}
	l := lister{enter: enter}
	l.add(parent, name, rel, st)
	return l.found, l.unreadable, nil
}

type lister struct {
	enter      func(Entry) bool
	found      []Entry
	unreadable []string
}

func (l *lister) add(parent *os.File, name, rel string, st unix.Stat_t) {
	mode := uint32(st.Mode) //nolint:unconvert // the type differs between systems
	e := Entry{Path: rel, Kind: kindOf(mode), Size: st.Size}
	e.Exec = e.Kind == File && mode&0o100 != 0
	l.found = append(l.found, e)
	if e.Kind != Folder || !l.enter(e) {
		return
	}
	dir, err := openFolder(parent, name)
	if err != nil {
		l.unreadable = append(l.unreadable, rel)
		return
	}
	defer func() { _ = dir.Close() }()
	names, err := dir.Readdirnames(-1)
	if err != nil {
		l.unreadable = append(l.unreadable, rel)
	}
	slices.Sort(names)
	for _, n := range names {
		st, err := lstatat(dir, n)
		if errors.Is(err, fs.ErrNotExist) {
			continue // deleted since the folder was read
		}
		if err != nil {
			l.unreadable = append(l.unreadable, rel+"/"+n)
			continue
		}
		l.add(dir, n, rel+"/"+n, st)
	}
}

// readTries is how often a file that changes while being read is read again.
const readTries = 4

// Read returns a file as it was at one moment, or ErrChanging, ErrTooBig or
// ErrNotFile.
func (d *Dir) Read(rel string, limit int64) (Content, error) {
	parent, name, err := d.openParent(rel, false)
	if err != nil {
		return Content{}, err
	}
	defer func() { _ = parent.Close() }()
	return d.readIn(parent, name, limit)
}

func (d *Dir) readIn(parent *os.File, name string, limit int64) (Content, error) {
	path := filepath.Join(parent.Name(), name)
	for try := range readTries {
		if try > 0 {
			time.Sleep(time.Duration(try) * 5 * time.Millisecond)
		}
		c, err := d.readOnce(parent, name, limit)
		if errors.Is(err, ErrChanging) {
			continue
		}
		if err != nil {
			return Content{}, fmt.Errorf("reading %s: %w", path, err)
		}
		return c, nil
	}
	return Content{}, fmt.Errorf("%s: %w", path, ErrChanging)
}

func (d *Dir) readOnce(parent *os.File, name string, limit int64) (Content, error) {
	// Without O_NONBLOCK, opening a pipe would wait for a writer.
	fd, err := openat(int(parent.Fd()), name, unix.O_NOFOLLOW|unix.O_NONBLOCK, 0)
	if errors.Is(err, unix.ELOOP) || errors.Is(err, unix.ENXIO) || errors.Is(err, unix.EOPNOTSUPP) {
		return Content{}, ErrNotFile
	}
	if err != nil {
		return Content{}, err
	}
	f := os.NewFile(uintptr(fd), name)
	defer func() { _ = f.Close() }()

	before, err := stat(f)
	if err != nil {
		return Content{}, err
	}
	mode := uint32(before.Mode) //nolint:unconvert // the type differs between systems
	if kindOf(mode) != File {
		return Content{}, ErrNotFile
	}
	if before.Size > limit {
		return Content{}, ErrTooBig
	}
	// A second write within one step of the file system's clock leaves the same
	// time, so wait until the last write is at least that old.
	if age := time.Since(time.Unix(before.Mtim.Unix())); clockStep > 0 && age < clockStep {
		time.Sleep(clockStep - max(age, 0))
	}
	b, err := io.ReadAll(io.LimitReader(f, limit+1))
	if err != nil {
		return Content{}, err //nolint:wrapcheck // the caller adds the path
	}
	if err := d.step("read"); err != nil {
		return Content{}, err
	}
	after, err := stat(f)
	if err != nil {
		return Content{}, err
	}
	if before.Mtim != after.Mtim || before.Ctim != after.Ctim || before.Size != after.Size || int64(len(b)) != after.Size {
		return Content{}, ErrChanging
	}
	return Content{Bytes: b, Exec: mode&0o100 != 0}, nil
}

func stat(f *os.File) (unix.Stat_t, error) {
	var st unix.Stat_t
	if err := unix.Fstat(int(f.Fd()), &st); err != nil {
		return st, fmt.Errorf("checking %s: %w", f.Name(), err)
	}
	return st, nil
}

// IsCheckout reports whether the folder at rel is the root of a Git checkout of its
// own: a repository, a submodule or a linked worktree.
func (d *Dir) IsCheckout(rel string) (bool, error) {
	parent, name, err := d.openParent(rel, false)
	if err != nil {
		return false, err
	}
	defer func() { _ = parent.Close() }()
	dir, err := openFolder(parent, name)
	if err != nil {
		return false, err
	}
	defer func() { _ = dir.Close() }()
	_, err = lstatat(dir, ".git")
	if errors.Is(err, fs.ErrNotExist) {
		return false, nil
	}
	return err == nil, err
}
