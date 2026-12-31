package projfs

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path"
	"runtime"
	"slices"

	"golang.org/x/sys/unix"
	"golang.org/x/text/cases"
	"golang.org/x/text/unicode/norm"
)

// FoldsNames says that this system usually treats "A.md" and "a.md" as one file.
const FoldsNames = runtime.GOOS == "darwin"

// Fold returns the form in which macOS compares names: without case, and with
// accents apart. For names that are on disk, Spelling is exact.
func Fold(p string) string { return norm.NFD.String(cases.Fold().String(norm.NFD.String(p))) }

// Spelling returns rel as it is spelled on disk. On macOS a file is also found under
// other spellings. If there is no such file, the error is fs.ErrNotExist.
func (d *Dir) Spelling(rel string) (string, error) {
	parent, name, err := d.openParent(rel, false)
	if errors.Is(err, ErrNotFolder) {
		return "", fmt.Errorf("%s: %w", rel, fs.ErrNotExist)
	}
	if err != nil {
		return "", err
	}
	defer func() { _ = parent.Close() }()
	name, err = spellingIn(parent, name)
	if err != nil {
		return "", err
	}
	dir := path.Dir(rel)
	if dir == "." {
		return name, nil
	}
	if dir, err = d.Spelling(dir); err != nil {
		return "", err
	}
	return dir + "/" + name, nil
}

func spellingIn(dir *os.File, name string) (string, error) {
	st, err := lstatat(dir, name)
	if errors.Is(err, unix.ENOTDIR) {
		err = fs.ErrNotExist
	}
	if err != nil {
		return "", err
	}
	names, err := dir.Readdirnames(-1)
	if err != nil {
		return "", fmt.Errorf("reading %s: %w", dir.Name(), err)
	}
	if slices.Contains(names, name) {
		return name, nil
	}
	for _, n := range names {
		if other, err := lstatat(dir, n); err == nil && other.Ino == st.Ino && other.Dev == st.Dev && Fold(n) == Fold(name) {
			return n, nil
		}
	}
	return "", fmt.Errorf("%s: %w", name, fs.ErrNotExist)
}
