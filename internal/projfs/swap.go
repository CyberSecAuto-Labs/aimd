package projfs

import (
	"bytes"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"math"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"time"

	"golang.org/x/sys/unix"

	"github.com/CyberSecAuto-Labs/aimd/internal/history"
)

// keepFor is how long a displaced file stays. An editor that still has the old
// file open can write into it after the swap.
const keepFor = 24 * time.Hour

// Note says what a prepared or displaced file belongs to.
type Note struct {
	ID     string           `json:"id"`
	Key    string           `json:"key"`
	Path   string           `json:"path"`
	Source history.CommitID `json:"source"` // the version being restored
	Backup history.CommitID `json:"backup"` // the save of the replaced content
	At     time.Time        `json:"at"`
}

// diskNote is a Note on disk. Staged identifies the prepared file, so that after a
// crash it is clear whether the file beside the note is that one or the displaced one.
type diskNote struct {
	Note
	Staged uint64 `json:"staged"`
	Exec   bool   `json:"exec,omitempty"`
}

// Outcome is what Replace displaced.
type Outcome struct {
	NoteID   string
	Expected bool // it was the content the proof covers
	// Displaced is the content when it was not the expected one, or nil if it is
	// not an ordinary file that can be read.
	Displaced *Content
	Where     string
}

const (
	itemPrefix = "restore-"
	contentF   = "content"
	noteF      = "note.json"
	sinceF     = "since" // when the swap was made
	// goingSuffix marks a file that is being deleted.
	goingSuffix = ".going"
)

// itemID is what aimd calls its items. Other names are somebody else's.
var itemID = regexp.MustCompile(`^\d{8}-\d{6}-[0-9a-f]{12}$`)

// Replace swaps c with the file at rel in one step. It needs the proof that the
// current content is saved, and verify to check that proof against the store. The
// displaced file is kept: see Leftovers.
func (d *Dir) Replace(rel string, c Content, p history.Proof, verify func(history.Proof) error, n Note) (Outcome, error) {
	if n.Path != rel {
		return Outcome{}, fmt.Errorf("the note is about %q, not %q", n.Path, rel)
	}
	parent, name, err := d.openParent(rel, false)
	if err != nil {
		return Outcome{}, err
	}
	defer func() { _ = parent.Close() }()
	current, err := d.readIn(parent, name, SizeLimit)
	if err != nil {
		return Outcome{}, err
	}
	if !p.Covers(n.Key, rel, current.Bytes, current.Exec) {
		return Outcome{}, fmt.Errorf("%s has content that is not saved", rel)
	}
	if err := verify(p); err != nil {
		return Outcome{}, fmt.Errorf("checking the save of %s: %w", rel, err)
	}

	it, err := d.prepare(c, n)
	if err != nil {
		return Outcome{}, err
	}
	defer it.close()
	if err := d.step("swap"); err != nil {
		return Outcome{}, err
	}
	if err := errors.Join(d.ready(rel, parent), stillFile(parent, name, rel)); err != nil {
		return Outcome{}, errors.Join(err, it.remove())
	}
	if err := d.exchange(int(it.dir.Fd()), contentF, int(parent.Fd()), name); err != nil {
		return Outcome{}, errors.Join(fmt.Errorf("replacing %s: %w", rel, err), it.remove())
	}
	if err := stillFile(it.dir, contentF, rel); err != nil && d.swapBack(it, parent, name, c) {
		return Outcome{}, errors.Join(err, it.remove())
	}
	if err := d.step("swapped"); err != nil {
		return Outcome{}, err
	}

	out := Outcome{NoteID: it.id, Where: filepath.Join(it.dir.Name(), contentF)}
	if err := it.startDay(d.now()); err != nil {
		return out, err
	}
	if err := takeMode(it.file, it.dir, c.Exec); err != nil {
		return out, fmt.Errorf("setting permissions of %s: %w", rel, err)
	}
	if err := errors.Join(flush(it.file), flushFolder(parent), flushFolder(it.dir)); err != nil {
		return out, err
	}
	displaced, err := d.readIn(it.dir, contentF, SizeLimit)
	if err != nil {
		return out, nil //nolint:nilerr // not a readable file: reported as unexpected and kept
	}
	out.Expected = p.Covers(n.Key, rel, displaced.Bytes, displaced.Exec)
	if !out.Expected {
		out.Displaced = &displaced
	}
	return out, d.stillAt(rel, parent)
}

// takeMode gives a new file the permissions of the one it displaced, which is in dir.
func takeMode(f, dir *os.File, exec bool) error {
	mode := newMode(exec)
	if st, err := lstatat(dir, contentF); err == nil && kindOf(uint32(st.Mode)) == File { //nolint:unconvert // the type differs between systems
		mode = likeMode(os.FileMode(st.Mode)&0o777, exec)
	}
	return f.Chmod(mode) //nolint:wrapcheck // the caller knows the file's real name
}

// finishMode does what a restore stopped right after the swap could not do. A file that
// was replaced or given other permissions since is left alone, and so is an executable
// one: without that, it still differs from the version, so the next restore replaces it.
func (d *Dir) finishMode(dir *os.File, l Leftover) error {
	if l.exec {
		return nil
	}
	parent, name, err := d.openParent(l.Note.Path, false)
	if err != nil {
		return nil //nolint:nilerr // it is not there any more
	}
	defer func() { _ = parent.Close() }()
	fd, err := openat(int(parent.Fd()), name, unix.O_NOFOLLOW|unix.O_NONBLOCK, 0)
	if err != nil {
		return nil //nolint:nilerr // it is not there any more
	}
	f := os.NewFile(uintptr(fd), filepath.Join(parent.Name(), name))
	defer func() { _ = f.Close() }()
	st, err := stat(f)
	if err != nil || st.Ino != l.staged || os.FileMode(st.Mode)&0o777 != newMode(false) {
		return err
	}
	if err := takeMode(f, dir, false); err != nil {
		return fmt.Errorf("setting permissions of %s: %w", l.Note.Path, err)
	}
	return nil
}

// stillFile returns an error if something else than a file is there by now.
func stillFile(dir *os.File, name, rel string) error {
	st, err := lstatat(dir, name)
	if err != nil {
		return err
	}
	if kind := kindOf(uint32(st.Mode)); kind != File { //nolint:unconvert // the type differs between systems
		return fmt.Errorf("there is a %s at %s now: %w", kind, rel, ErrNotFile)
	}
	return nil
}

// swapBack undoes a swap that took something else than a file out of the project. It
// returns false if that is not possible without taking an edit away.
func (d *Dir) swapBack(it *item, parent *os.File, name string, c Content) bool {
	own, err := stat(it.file)
	if err != nil {
		return false
	}
	now, err := lstatat(parent, name)
	if err != nil || now.Ino != own.Ino {
		return false
	}
	if content, err := d.readIn(parent, name, SizeLimit); err != nil || !bytes.Equal(content.Bytes, c.Bytes) {
		return false
	}
	return d.exchange(int(it.dir.Fd()), contentF, int(parent.Fd()), name) == nil
}

// ready makes the last checks before a file is put into the project.
func (d *Dir) ready(rel string, parent *os.File) error {
	if d.Guard != nil {
		if err := d.Guard(rel); err != nil {
			return err
		}
	}
	return d.stillAt(rel, parent)
}

// Create puts a new file at rel, making its folders. If something is there by then,
// it returns ErrExists and leaves that alone.
func (d *Dir) Create(rel string, c Content, n Note) error {
	if n.Path != rel {
		return fmt.Errorf("the note is about %q, not %q", n.Path, rel)
	}
	if err := history.CheckPath(rel); err != nil {
		return fmt.Errorf("%q: %w", rel, err)
	}
	it, err := d.prepare(c, n)
	if err != nil {
		return err
	}
	defer it.close()
	parent, name, err := d.openParent(rel, true)
	if err != nil {
		return errors.Join(err, it.remove())
	}
	defer func() { _ = parent.Close() }()
	if err := it.file.Chmod(newMode(c.Exec)); err != nil {
		return errors.Join(fmt.Errorf("setting permissions of %s: %w", rel, err), it.remove())
	}
	if err := d.step("swap"); err != nil {
		return err
	}
	if err := d.ready(rel, parent); err != nil {
		return errors.Join(err, it.remove())
	}
	if err := moveNew(int(it.dir.Fd()), contentF, int(parent.Fd()), name); err != nil {
		if errors.Is(err, unix.EEXIST) {
			err = ErrExists
		}
		return errors.Join(fmt.Errorf("creating %s: %w", rel, err), it.remove())
	}
	if err := d.step("swapped"); err != nil {
		return err
	}
	if err := errors.Join(flush(it.file), flushFolder(parent)); err != nil {
		return err
	}
	return errors.Join(it.remove(), d.stillAt(rel, parent))
}

func newMode(exec bool) os.FileMode {
	if exec {
		return 0o700
	}
	return 0o600
}

// likeMode is mode, executable by those who can read it or by nobody.
func likeMode(mode os.FileMode, exec bool) os.FileMode {
	mode &^= 0o111
	if exec {
		mode |= mode & 0o444 >> 2
		mode |= 0o100
	}
	return mode
}

// item is one folder in the staging folder: a file and its note.
type item struct {
	id    string
	stage *os.File
	dir   *os.File
	file  *os.File
}

// prepare writes c and its note to the staging folder and flushes both. The note
// comes before the content, so that content without a note is never taken for
// something that was only prepared.
func (d *Dir) prepare(c Content, n Note) (*item, error) {
	if err := d.step("stage"); err != nil {
		return nil, err
	}
	stage, err := d.openStage(true)
	if err != nil {
		return nil, err
	}
	it := &item{stage: stage}
	if err := it.fill(d, c, n); err != nil {
		it.close()
		return nil, err
	}
	return it, nil
}

func (it *item) fill(d *Dir, c Content, n Note) error {
	it.id = n.At.UTC().Format("20060102-150405-") + randomID()
	name := itemPrefix + it.id
	if err := makeFolder(it.stage, name, 0o700); err != nil {
		return err
	}
	var err error
	if it.dir, err = openFolder(it.stage, name); err != nil {
		return err
	}
	if it.file, err = writeNew(it.dir, contentF, nil); err != nil {
		return errors.Join(err, it.remove())
	}
	if err := d.step("note"); err != nil {
		return err
	}
	st, err := stat(it.file)
	if err != nil {
		return errors.Join(err, it.remove())
	}
	n.ID = it.id
	data, err := json.Marshal(diskNote{Note: n, Staged: st.Ino, Exec: c.Exec})
	if err != nil {
		return errors.Join(fmt.Errorf("writing the note: %w", err), it.remove())
	}
	note, err := writeNew(it.dir, noteF, data)
	if err != nil {
		return errors.Join(err, it.remove())
	}
	_ = note.Close()
	if err := errors.Join(flushFolder(it.dir), flushFolder(it.stage)); err != nil {
		return errors.Join(err, it.remove())
	}
	if _, err := it.file.Write(c.Bytes); err != nil {
		return errors.Join(fmt.Errorf("writing %s: %w", it.file.Name(), err), it.remove())
	}
	if err := flush(it.file); err != nil {
		return errors.Join(err, it.remove())
	}
	return nil
}

func randomID() string {
	b := make([]byte, 6)
	_, _ = rand.Read(b) // never fails
	return hex.EncodeToString(b)
}

// writeNew creates a private file and flushes it.
func writeNew(dir *os.File, name string, b []byte) (*os.File, error) {
	path := filepath.Join(dir.Name(), name)
	fd, err := openat(int(dir.Fd()), name, unix.O_RDWR|unix.O_CREAT|unix.O_EXCL|unix.O_NOFOLLOW, 0o600)
	if err != nil {
		return nil, fmt.Errorf("creating %s: %w", path, err)
	}
	f := os.NewFile(uintptr(fd), path)
	if _, err := f.Write(b); err != nil {
		_ = f.Close()
		return nil, fmt.Errorf("writing %s: %w", path, err)
	}
	if err := flush(f); err != nil {
		_ = f.Close()
		return nil, err
	}
	return f, nil
}

func (it *item) close() {
	for _, f := range []*os.File{it.file, it.dir, it.stage} {
		if f != nil {
			_ = f.Close()
		}
	}
}

// startDay writes down when the file was displaced. Preparing it may have been long
// before, if the computer slept in between.
func (it *item) startDay(now time.Time) error {
	f, err := writeNew(it.dir, sinceF, []byte(now.UTC().Format(time.RFC3339Nano)))
	if err != nil {
		return err
	}
	_ = f.Close()
	return flushFolder(it.dir)
}

// remove deletes the prepared file and its note. The caller knows that the file is
// not the only copy of anything.
func (it *item) remove() error {
	if err := unix.Unlinkat(int(it.dir.Fd()), contentF, 0); err != nil && !errors.Is(err, unix.ENOENT) {
		return fmt.Errorf("removing %s: %w", filepath.Join(it.dir.Name(), contentF), err)
	}
	return it.removeEmpty()
}

// removeEmpty deletes the folder of an item that has no content any more. If it has
// other files, somebody else put them there: they stay, and so does the note.
func (it *item) removeEmpty() error {
	dir := int(it.dir.Fd())
	notes := map[string][]byte{}
	for _, name := range []string{sinceF, noteF} {
		b, err := readAll(it.dir, name)
		if errors.Is(err, fs.ErrNotExist) {
			continue
		}
		if err != nil {
			return err
		}
		notes[name] = b
		if err := unix.Unlinkat(dir, name, 0); err != nil {
			return fmt.Errorf("removing %s: %w", filepath.Join(it.dir.Name(), name), err)
		}
	}
	err := unix.Unlinkat(int(it.stage.Fd()), itemPrefix+it.id, unix.AT_REMOVEDIR)
	if err == nil {
		return nil
	}
	for name, b := range notes {
		f, backErr := writeNew(it.dir, name, b)
		if backErr != nil {
			return errors.Join(err, backErr)
		}
		_ = f.Close()
	}
	if errors.Is(err, unix.ENOTEMPTY) || errors.Is(err, unix.EEXIST) {
		return fmt.Errorf("%s has files that are not aimd's: %w", it.dir.Name(), ErrKept)
	}
	return fmt.Errorf("removing %s: %w", it.dir.Name(), err)
}

func readAll(dir *os.File, name string) ([]byte, error) {
	path := filepath.Join(dir.Name(), name)
	fd, err := openat(int(dir.Fd()), name, unix.O_NOFOLLOW|unix.O_NONBLOCK, 0)
	if err != nil {
		return nil, fmt.Errorf("opening %s: %w", path, err)
	}
	f := os.NewFile(uintptr(fd), path)
	defer func() { _ = f.Close() }()
	b, err := io.ReadAll(f)
	if err != nil {
		return nil, fmt.Errorf("reading %s: %w", path, err)
	}
	return b, nil
}

// Leftover is a file kept in the staging folder.
type Leftover struct {
	Note Note
	// Swapped means the file came out of the project, or that it is not clear where
	// it came from. Otherwise it is only a copy of a save that was prepared and never
	// used.
	Swapped bool
	Where   string
	Content *Content // nil when it is not an ordinary file, or not a readable one
	damaged bool
	since   time.Time // of the swap, zero if that is not known
	staged  uint64    // the inode of the file that was prepared, 0 if that is not known
	exec    bool      // the prepared file is executable
	id      string
}

// Leftovers lists what earlier restores left behind, finished or not.
func (d *Dir) Leftovers() ([]Leftover, error) {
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
	slices.Sort(names) // oldest first
	var found []Leftover
	for _, name := range names {
		id, ok := strings.CutPrefix(name, itemPrefix)
		if !ok {
			continue
		}
		l, err := d.leftover(stage, id)
		if err != nil {
			return nil, err
		}
		found = append(found, l)
	}
	return found, nil
}

func (d *Dir) leftover(stage *os.File, id string) (Leftover, error) {
	unclear := Leftover{id: id, Where: filepath.Join(stage.Name(), itemPrefix+id), Swapped: true, damaged: true}
	if !itemID.MatchString(id) {
		return unclear, nil
	}
	dir, err := openFolder(stage, itemPrefix+id)
	if errors.Is(err, ErrNotFolder) {
		return unclear, nil
	}
	if err != nil {
		return Leftover{}, err
	}
	defer func() { _ = dir.Close() }()
	l := Leftover{id: id, Where: filepath.Join(dir.Name(), contentF)}

	note, noteErr := d.readIn(dir, noteF, 1<<20)
	switch {
	case noteErr != nil: // also when there is none
		l.damaged = true
	default:
		var n diskNote
		if err := json.Unmarshal(note.Bytes, &n); err != nil || n.ID != id || n.Staged == 0 {
			l.damaged = true
		}
		l.Note, l.staged, l.exec = n.Note, n.Staged, n.Exec
	}
	if b, err := readAll(dir, sinceF); err == nil {
		l.since, _ = time.Parse(time.RFC3339Nano, string(b)) // zero if damaged
	}

	name := contentF
	st, err := lstatat(dir, contentF)
	going, goingErr := lstatat(dir, contentF+goingSuffix)
	switch {
	case goingErr == nil && err == nil:
		// Deleting was interrupted, and then somebody put another file there.
		unclear.Note = l.Note
		return unclear, nil
	case goingErr == nil:
		name, st, err = contentF+goingSuffix, going, nil
		l.Where = filepath.Join(dir.Name(), name)
	}
	if errors.Is(err, fs.ErrNotExist) {
		// Moved into place as a new file. But aimd never leaves a damaged note alone.
		l.Swapped = l.damaged && !errors.Is(noteErr, fs.ErrNotExist)
		return l, nil
	}
	if err != nil {
		return l, err
	}
	// An empty file without a good note is what an interrupted preparation leaves,
	// unless the time of a swap is beside it.
	_, sinceErr := lstatat(dir, sinceF)
	l.Swapped = st.Ino != l.staged && (!l.damaged || st.Size > 0 || sinceErr == nil)
	if c, err := d.readIn(dir, name, SizeLimit); err == nil {
		l.Content = &c
	}
	return l, nil
}

// Discard deletes a leftover. One that came out of the project must be a day old,
// and p must prove that its content, as it is now, is saved. ErrKept means that it
// stays for good, unless its content gets saved.
func (d *Dir) Discard(l Leftover, p history.Proof, verify func(history.Proof) error, now time.Time) error {
	stage, err := d.openStage(false)
	if err != nil {
		return err
	}
	d.staged = true
	it := &item{id: l.id, stage: stage}
	defer it.close()
	// Look again: an editor may have written to it since.
	l, err = d.leftover(stage, l.id)
	if err != nil {
		return err
	}
	switch {
	case l.Swapped && l.damaged:
		return fmt.Errorf("%s: its note is missing or damaged: %w", l.Where, ErrKept)
	case l.Swapped && l.Content == nil:
		return fmt.Errorf("%s: %w: %w", l.Where, ErrNotFile, ErrKept)
	}
	if it.dir, err = openFolder(stage, itemPrefix+l.id); err != nil {
		return err
	}
	if !l.Swapped {
		return it.remove()
	}
	if l.since.IsZero() {
		// Stopped right after the swap, whenever that was.
		if err := d.finishMode(it.dir, l); err != nil {
			return err
		}
		if err := unix.Unlinkat(int(it.dir.Fd()), sinceF, 0); err != nil && !errors.Is(err, unix.ENOENT) {
			return fmt.Errorf("%s: %w", l.Where, err)
		}
		l.since = now
		if err := it.startDay(now); err != nil {
			return err
		}
	}
	switch {
	case now.Sub(l.since) < keepFor:
		return fmt.Errorf("%s: %w", l.Where, ErrTooSoon)
	case !p.Covers(l.Note.Key, l.Note.Path, l.Content.Bytes, l.Content.Exec):
		return fmt.Errorf("%s has content that is not saved: %w", l.Where, ErrKept)
	}
	if err := verify(p); err != nil {
		return fmt.Errorf("checking the save of %s: %w", l.Note.Path, err)
	}
	err = d.drop(it.dir, contentF, func(c Content) bool { return p.Covers(l.Note.Key, l.Note.Path, c.Bytes, c.Exec) })
	if err != nil {
		return err
	}
	return it.removeEmpty()
}

// drop deletes a kept file if saved still says so for its content as it is now. An
// editor can write to it, or put another file in its place, at any moment. So drop
// renames it, looks again, and only then deletes what has the new name. Stopped on
// the way, it goes on from there the next time.
func (d *Dir) drop(dir *os.File, name string, saved func(Content) bool) error {
	path, going, at := filepath.Join(dir.Name(), name), name+goingSuffix, int(dir.Fd())
	if err := d.step("discard"); err != nil {
		return err
	}
	err := moveNew(at, name, at, going)
	if errors.Is(err, unix.ENOENT) {
		_, err = lstatat(dir, going)
	}
	if errors.Is(err, unix.EEXIST) {
		return fmt.Errorf("%s: there are two files now: %w", path, ErrKept)
	}
	if err != nil {
		return fmt.Errorf("removing %s: %w", path, err)
	}
	keep := func(why string) error {
		if err := moveNew(at, going, at, name); err != nil && !errors.Is(err, unix.EEXIST) {
			return fmt.Errorf("putting back %s: %w", path, err)
		}
		return fmt.Errorf("%s %s: %w", path, why, ErrKept)
	}

	fd, err := openat(at, going, unix.O_NOFOLLOW|unix.O_NONBLOCK, 0)
	if err != nil {
		return keep("is not an ordinary file")
	}
	f := os.NewFile(uintptr(fd), path)
	defer func() { _ = f.Close() }()
	before, err := d.readIn(dir, going, SizeLimit)
	if err != nil || !saved(before) {
		return keep("has content that is not saved")
	}
	if err := d.step("discarded"); err != nil {
		return err
	}
	if now, err := d.readIn(dir, going, SizeLimit); err != nil || !bytes.Equal(now.Bytes, before.Bytes) {
		return keep("was written to just now")
	}
	if err := unix.Unlinkat(at, going, 0); err != nil {
		return fmt.Errorf("removing %s: %w", path, err)
	}
	// The last look: the content can still be brought back.
	last, err := io.ReadAll(io.NewSectionReader(f, 0, math.MaxInt64))
	if err != nil {
		return fmt.Errorf("reading %s: %w", path, err)
	}
	if bytes.Equal(last, before.Bytes) {
		return nil
	}
	back, err := writeNew(dir, name, last)
	if err != nil {
		return err
	}
	_ = back.Close()
	return fmt.Errorf("%s was written to just now: %w", path, ErrKept)
}

// AdoptPlain moves what is in the staging folder of a project without Git to the one
// inside .git, after the project became a repository: git would show it otherwise.
func (d *Dir) AdoptPlain() error {
	if d.git == nil {
		return nil
	}
	from, err := openFolder(d.root, PlainStaging)
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	defer func() { _ = from.Close() }()
	to, err := d.openStage(true)
	if err != nil {
		return err
	}
	defer func() { _ = to.Close() }()
	names, err := from.Readdirnames(-1)
	if err != nil {
		return fmt.Errorf("reading %s: %w", from.Name(), err)
	}
	for _, name := range names {
		if err := d.step("adopt"); err != nil {
			return err
		}
		if err := moveNew(int(from.Fd()), name, int(to.Fd()), name); err != nil {
			return fmt.Errorf("moving %s into .git: %w", filepath.Join(from.Name(), name), err)
		}
	}
	if err := errors.Join(flushFolder(to), flushFolder(from)); err != nil {
		return err
	}
	if err := unix.Unlinkat(int(d.root.Fd()), PlainStaging, unix.AT_REMOVEDIR); err != nil {
		return fmt.Errorf("removing %s: %w", from.Name(), err)
	}
	return nil
}

// CanSwap returns an error if files at the given paths could not be replaced in one
// step, for example because .git is on another disk.
func (d *Dir) CanSwap(rels ...string) error {
	stage, err := d.openStage(true)
	if err != nil {
		return err
	}
	defer func() { _ = stage.Close() }()
	if err := d.sameDisk(stage, rels); err != nil {
		return err
	}
	names := []string{"try-" + randomID(), "try-" + randomID()}
	for _, n := range names {
		f, err := writeNew(stage, n, []byte(n))
		if err != nil {
			return err
		}
		_ = f.Close()
		defer func() { _ = unix.Unlinkat(int(stage.Fd()), n, 0) }()
	}
	if err := d.exchange(int(stage.Fd()), names[0], int(stage.Fd()), names[1]); err != nil {
		return fmt.Errorf("this disk cannot swap two files in one step: %w", err)
	}
	c, err := d.readIn(stage, names[0], 100)
	if err != nil || !bytes.Equal(c.Bytes, []byte(names[1])) {
		return errors.Join(errors.New("this disk does not swap files correctly"), err)
	}
	return nil
}

func (d *Dir) sameDisk(stage *os.File, rels []string) error {
	want, err := d.diskOf(stage)
	if err != nil {
		return err
	}
	check := func(f *os.File) error {
		got, err := d.diskOf(f)
		if err != nil {
			return err
		}
		if got != want {
			return fmt.Errorf("%s: %w", f.Name(), ErrOtherDisk)
		}
		return nil
	}
	if err := check(d.root); err != nil {
		return err
	}
	for _, rel := range rels {
		parent, _, err := d.openParent(rel, false)
		// Missing folders will be made on the disk of the nearest one that exists.
		for errors.Is(err, fs.ErrNotExist) {
			rel = path.Dir(rel)
			parent, _, err = d.openParent(rel, false)
		}
		if err != nil {
			return err
		}
		err = check(parent)
		_ = parent.Close()
		if err != nil {
			return err
		}
	}
	return nil
}
