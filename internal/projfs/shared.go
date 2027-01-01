package projfs

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"time"

	"golang.org/x/sys/unix"
)

// Shared is a file that other programs also write.
type Shared int

// The shared files.
const (
	Exclude    Shared = iota // info/exclude in the git folder
	SearchFile               // .ignore in the project
)

// SearchFileName is the name of SearchFile.
const SearchFileName = ".ignore"

// openShared opens the folder that holds a shared file.
func (d *Dir) openShared(s Shared) (*os.File, string, error) {
	if s == SearchFile {
		dir, name, err := d.openParent(SearchFileName, false)
		return dir, name, err
	}
	if d.git == nil {
		return nil, "", fmt.Errorf("%s is not a git repository", d.path)
	}
	if err := makeFolder(d.git, "info", 0o755); err != nil {
		return nil, "", err
	}
	dir, err := openFolder(d.git, "info")
	return dir, "exclude", err
}

// ReadShared returns the content of a shared file, nil if there is none. A symlink
// or anything else that is not an ordinary file is ErrNotFile.
func (d *Dir) ReadShared(s Shared) ([]byte, error) {
	dir, name, err := d.openShared(s)
	if err != nil {
		return nil, err
	}
	defer func() { _ = dir.Close() }()
	b, _, err := d.sharedContent(dir, name)
	return b, err
}

func (d *Dir) sharedContent(dir *os.File, name string) ([]byte, os.FileMode, error) {
	c, err := d.readIn(dir, name, SizeLimit)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, 0o644, nil
	}
	if err != nil {
		return nil, 0, err
	}
	st, err := lstatat(dir, name)
	if err != nil {
		return nil, 0, err
	}
	return append([]byte{}, c.Bytes...), os.FileMode(st.Mode) & 0o777, nil
}

const sharedTries = 6

// EditShared changes a shared file. edit gets the current content, nil when there is
// no file, and returns the new one, nil to delete the file. It may run more than
// once: if somebody else changed the file in between, it runs again on their
// version. If it returns an error then, their version goes back to its place first,
// and EditShared returns the error. What was displaced is kept for a day, like files that Replace displaced.
func (d *Dir) EditShared(s Shared, edit func(old []byte) ([]byte, error)) error {
	dir, name, err := d.openShared(s)
	if err != nil {
		return err
	}
	defer func() { _ = dir.Close() }()
	base, mode, err := d.sharedContent(dir, name)
	if err != nil {
		return err
	}
	// Most of the time there is nothing to do.
	want, err := edit(base)
	if err != nil {
		return err
	}
	d.forgetShared()
	if same(want, base) {
		return nil
	}

	stage, err := d.openStage(true)
	if err != nil {
		return err
	}
	defer func() { _ = stage.Close() }()
	e := &sharedEdit{d: d, dir: dir, stage: stage, name: name, edit: edit, base: base, mode: mode}
	for range sharedTries {
		done, err := e.try()
		if errors.Is(err, unix.EXDEV) {
			return fmt.Errorf("%s: %w", filepath.Join(dir.Name(), name), ErrOtherDisk)
		}
		if err != nil {
			return err
		}
		if done {
			return errors.Join(e.refused, e.keep())
		}
	}
	return e.giveUp()
}

type sharedEdit struct {
	d          *Dir
	dir, stage *os.File
	name       string
	edit       func([]byte) ([]byte, error)

	base []byte // the version by others that the edit starts from
	mode os.FileMode
	// put is what this edit last put there, valid once placed is set.
	placed  bool
	put     []byte
	own     uint64            // its inode
	from    string            // the displaced file that held base
	refused error             // why base must stay as it is
	kept    map[string][]byte // displaced files, with the content that was dealt with
}

// try makes one attempt. It returns false when it has to look again.
func (e *sharedEdit) try() (bool, error) {
	expect := e.base
	if e.placed {
		expect = e.put
		if e.from != "" {
			// Its writer may still have it open and add more.
			now, _, err := e.d.sharedContent(e.stage, e.from)
			if err != nil {
				return false, err
			}
			e.base, e.kept[e.from] = now, now
		}
	}
	want, err := e.edit(e.base)
	if err != nil && !e.placed {
		return false, err
	}
	if e.refused = err; err != nil {
		want = e.base
	}
	if same(want, expect) {
		return true, nil
	}

	displaced, err := e.place(want, expect != nil)
	if errors.Is(err, unix.EEXIST) || errors.Is(err, unix.ENOENT) {
		// Created or deleted by somebody else.
		if e.placed {
			return false, e.giveUp()
		}
		e.base, e.mode, err = e.d.sharedContent(e.dir, e.name)
		return false, err
	}
	if err != nil {
		return false, err
	}
	first := !e.placed
	e.placed, e.put = true, want
	if displaced == "" {
		return true, nil
	}
	got, mode, err := e.d.sharedContent(e.stage, displaced)
	if err != nil {
		return false, fmt.Errorf("%s was replaced by something else, now in %s: %w", e.name, e.stage.Name(), err)
	}
	if mode != e.mode && want != nil {
		// Changed since it was read, perhaps to close the file to others.
		if err := e.chmod(mode); err != nil {
			return false, err
		}
	}
	e.mode = mode
	if e.kept == nil {
		e.kept = map[string][]byte{}
	}
	e.kept[displaced] = got
	if first {
		e.from = displaced
		return false, nil
	}
	if !same(got, expect) {
		return false, e.giveUp()
	}
	return false, nil
}

// chmod changes the permissions of what this edit put there, unless somebody else has
// replaced it.
func (e *sharedEdit) chmod(mode os.FileMode) error {
	fd, err := openat(int(e.dir.Fd()), e.name, unix.O_NOFOLLOW|unix.O_NONBLOCK, 0)
	if errors.Is(err, unix.ENOENT) {
		return nil
	}
	path := filepath.Join(e.dir.Name(), e.name)
	if err != nil {
		return fmt.Errorf("opening %s: %w", path, err)
	}
	f := os.NewFile(uintptr(fd), path)
	defer func() { _ = f.Close() }()
	if st, err := stat(f); err != nil || st.Ino != e.own {
		return err
	}
	if err := f.Chmod(mode); err != nil {
		return fmt.Errorf("setting permissions of %s: %w", path, err)
	}
	return nil
}

// place puts want in the shared file's place, or only takes that away when want is
// nil. It returns the name under which the file that was there is now staged.
func (e *sharedEdit) place(want []byte, exists bool) (displaced string, err error) {
	staged := e.d.sharedName(want)
	if want != nil {
		f, err := writeNew(e.stage, staged, want)
		if err != nil {
			return "", err
		}
		st, err := stat(f)
		if err = errors.Join(err, f.Chmod(e.mode), flush(f), f.Close()); err == nil {
			e.own = st.Ino
		}
		if err != nil {
			return "", errors.Join(err, e.unstage(staged))
		}
	}
	if err := e.d.step("shared"); err != nil {
		return "", err
	}
	stage, dir := int(e.stage.Fd()), int(e.dir.Fd())
	switch {
	case !exists:
		err = moveNew(stage, staged, dir, e.name)
	case want != nil:
		displaced, err = staged, e.d.exchange(stage, staged, dir, e.name)
	default:
		displaced, err = staged, moveNew(dir, e.name, stage, staged)
	}
	if err != nil {
		if want != nil {
			err = errors.Join(err, e.unstage(staged))
		}
		return "", fmt.Errorf("changing %s: %w", filepath.Join(e.dir.Name(), e.name), err)
	}
	return displaced, errors.Join(flushFolder(e.dir), flushFolder(e.stage))
}

func (e *sharedEdit) unstage(name string) error {
	if err := unix.Unlinkat(int(e.stage.Fd()), name, 0); err != nil {
		return fmt.Errorf("removing %s: %w", name, err)
	}
	return nil
}

// keep gives the displaced files the names under which forgetShared finds them.
func (e *sharedEdit) keep() error {
	for name, content := range e.kept {
		if err := moveNew(int(e.stage.Fd()), name, int(e.stage.Fd()), e.d.sharedName(content)); err != nil {
			return fmt.Errorf("keeping the old %s: %w", e.name, err)
		}
	}
	return nil
}

func (e *sharedEdit) giveUp() error {
	return fmt.Errorf("another program keeps changing %s; its other versions are in %s",
		filepath.Join(e.dir.Name(), e.name), e.stage.Name())
}

func same(a, b []byte) bool { return (a == nil) == (b == nil) && bytes.Equal(a, b) }

const (
	sharedPrefix = "shared-"
	sharedTime   = "20060102T150405Z"
)

// sharedName returns a name for a staged file that says when it was made and what it
// holds. A file with other content than its name says was changed after that.
func (d *Dir) sharedName(content []byte) string {
	sum := sha256.Sum256(content)
	return sharedPrefix + strings.Join([]string{d.now().UTC().Format(sharedTime), hex.EncodeToString(sum[:]), randomID()}, "-")
}

// ChangedCopies returns the displaced copies of shared files that somebody wrote to
// after they were displaced. aimd never deletes those.
func (d *Dir) ChangedCopies() ([]string, error) {
	stage, err := d.openStage(false)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	defer func() { _ = stage.Close() }()
	names, err := stage.Readdirnames(-1)
	if err != nil {
		return nil, fmt.Errorf("reading %s: %w", stage.Name(), err)
	}
	var changed []string
	for _, name := range names {
		if _, is, ok := sharedParts(name); ok {
			if c, err := d.readIn(stage, name, SizeLimit); err != nil || !is(c) {
				changed = append(changed, filepath.Join(stage.Name(), name))
			}
		}
	}
	return changed, nil
}

// forgetShared deletes displaced copies that are a day old and did not change.
func (d *Dir) forgetShared() {
	stage, err := d.openStage(false)
	if err != nil {
		return // nothing there; a real problem shows up when it is needed
	}
	d.staged = true
	defer func() { _ = stage.Close() }()
	names, _ := stage.Readdirnames(-1)
	for _, name := range names {
		if at, is, ok := sharedParts(name); ok && d.now().Sub(at) >= keepFor+time.Second { // the name has whole seconds
			_ = d.drop(stage, strings.TrimSuffix(name, goingSuffix), is) // stays if it changed: see ChangedCopies
		}
	}
}

func sharedParts(name string) (at time.Time, is func(Content) bool, ok bool) {
	rest, ok := strings.CutPrefix(name, sharedPrefix)
	parts := strings.Split(rest, "-")
	if !ok || len(parts) != 3 {
		return at, nil, false
	}
	at, err := time.Parse(sharedTime, parts[0])
	is = func(c Content) bool {
		sum := sha256.Sum256(c.Bytes)
		return hex.EncodeToString(sum[:]) == parts[1]
	}
	return at, is, err == nil
}
