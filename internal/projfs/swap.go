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
)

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
	if err := d.ready(rel, parent); err != nil {
		return Outcome{}, errors.Join(err, it.remove())
	}
	if err := d.exchange(int(it.dir.Fd()), contentF, int(parent.Fd()), name); err != nil {
		return Outcome{}, errors.Join(fmt.Errorf("replacing %s: %w", rel, err), it.remove())
	}
	if err := d.step("swapped"); err != nil {
		return Outcome{}, err
	}

	out := Outcome{NoteID: it.id, Where: filepath.Join(it.dir.Name(), contentF)}
	mode := newMode(c.Exec)
	if st, err := lstatat(it.dir, contentF); err == nil && kindOf(uint32(st.Mode)) == File { //nolint:unconvert // the type differs between systems
		mode = likeMode(os.FileMode(st.Mode)&0o777, c.Exec)
	}
	if err := it.file.Chmod(mode); err != nil {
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
	data, err := json.Marshal(diskNote{Note: n, Staged: st.Ino})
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

// remove deletes the prepared file and its note. The caller knows that the file is
// not the only copy of anything.
func (it *item) remove() error {
	for _, name := range []string{contentF, noteF} {
		if err := unix.Unlinkat(int(it.dir.Fd()), name, 0); err != nil && !errors.Is(err, unix.ENOENT) {
			return fmt.Errorf("removing %s: %w", filepath.Join(it.dir.Name(), name), err)
		}
	}
	if err := unix.Unlinkat(int(it.stage.Fd()), itemPrefix+it.id, unix.AT_REMOVEDIR); err != nil {
		return fmt.Errorf("removing %s: %w", it.dir.Name(), err)
	}
	return nil
}

// Leftover is a file kept in the staging folder.
type Leftover struct {
	Note Note
	// Swapped means the file came out of the project. Otherwise it is only a copy
	// of a save that was prepared and never used.
	Swapped bool
	Where   string
	Content *Content // nil when it is not an ordinary file, or not a readable one
	damaged bool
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
	dir, err := openFolder(stage, itemPrefix+id)
	if err != nil {
		return Leftover{}, err
	}
	defer func() { _ = dir.Close() }()
	l := Leftover{id: id, Where: filepath.Join(dir.Name(), contentF)}

	staged := uint64(0)
	note, err := d.readIn(dir, noteF, 1<<20)
	switch {
	case err != nil: // also when there is none
		l.damaged = true
	default:
		var n diskNote
		if err := json.Unmarshal(note.Bytes, &n); err != nil || n.ID != id || n.Staged == 0 {
			l.damaged = true
		}
		l.Note, staged = n.Note, n.Staged
	}

	st, err := lstatat(dir, contentF)
	if errors.Is(err, fs.ErrNotExist) {
		return l, nil // moved into place as a new file
	}
	if err != nil {
		return l, err
	}
	// An empty file without a good note is what an interrupted preparation leaves.
	l.Swapped = st.Ino != staged && (!l.damaged || st.Size > 0)
	if c, err := d.readIn(dir, contentF, SizeLimit); err == nil {
		l.Content = &c
	}
	return l, nil
}

// Discard deletes a leftover. One that came out of the project must be a day old,
// and p must prove that its content, as it is now, is saved.
func (d *Dir) Discard(l Leftover, p history.Proof, verify func(history.Proof) error, now time.Time) error {
	stage, err := d.openStage(false)
	if err != nil {
		return err
	}
	it := &item{id: l.id, stage: stage}
	defer it.close()
	// Look again: an editor may have written to it since.
	l, err = d.leftover(stage, l.id)
	if err != nil {
		return err
	}
	if it.dir, err = openFolder(stage, itemPrefix+l.id); err != nil {
		return err
	}
	if !l.Swapped {
		return it.remove()
	}
	switch {
	case l.damaged:
		return fmt.Errorf("%s: its note is missing or damaged", l.Where)
	case l.Content == nil:
		return fmt.Errorf("%s: %w", l.Where, ErrNotFile)
	case now.Sub(l.Note.At) < keepFor:
		return fmt.Errorf("%s: %w", l.Where, ErrTooSoon)
	case !p.Covers(l.Note.Key, l.Note.Path, l.Content.Bytes, l.Content.Exec):
		return fmt.Errorf("%s has content that is not saved", l.Where)
	}
	if err := verify(p); err != nil {
		return fmt.Errorf("checking the save of %s: %w", l.Note.Path, err)
	}
	err = d.drop(it.dir, contentF, func(c Content) bool { return p.Covers(l.Note.Key, l.Note.Path, c.Bytes, c.Exec) })
	if err != nil {
		return err
	}
	return it.remove()
}

// drop deletes a kept file if saved still says so for its content as it is now. An
// editor can write to it at any moment, so drop looks again right before deleting
// and also after, while it can still bring the content back.
func (d *Dir) drop(dir *os.File, name string, saved func(Content) bool) error {
	path := filepath.Join(dir.Name(), name)
	if err := d.step("discard"); err != nil {
		return err
	}
	fd, err := openat(int(dir.Fd()), name, unix.O_NOFOLLOW|unix.O_NONBLOCK, 0)
	if err != nil {
		return fmt.Errorf("opening %s: %w", path, err)
	}
	f := os.NewFile(uintptr(fd), path)
	defer func() { _ = f.Close() }()
	before, err := d.readIn(dir, name, SizeLimit)
	if err != nil {
		return err
	}
	if !saved(before) {
		return fmt.Errorf("%s has content that is not saved", path)
	}
	if err := unix.Unlinkat(int(dir.Fd()), name, 0); err != nil {
		return fmt.Errorf("removing %s: %w", path, err)
	}
	stop := d.step("discarded")
	after, err := io.ReadAll(io.NewSectionReader(f, 0, math.MaxInt64))
	if err != nil {
		return fmt.Errorf("reading %s: %w", path, err)
	}
	if bytes.Equal(after, before.Bytes) {
		return stop
	}
	back, err := writeNew(dir, name, after)
	if err != nil {
		return err
	}
	_ = back.Close()
	return errors.Join(fmt.Errorf("%s was written to just now, so it stays", path), stop)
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
