package projfs

import (
	"os"

	"golang.org/x/sys/unix"
)

// clockStep is how coarse file times are. macOS records nanoseconds.
const clockStep = 0

// exchange puts two files in each other's place in a single step.
func exchange(fromDir int, from string, toDir int, to string) error {
	return unix.RenameatxNp(fromDir, from, toDir, to, unix.RENAME_SWAP) //nolint:wrapcheck // callers add the path
}

// moveNew renames a file in a single step and refuses to overwrite anything.
func moveNew(fromDir int, from string, toDir int, to string) error {
	return unix.RenameatxNp(fromDir, from, toDir, to, unix.RENAME_EXCL) //nolint:wrapcheck // callers add the path
}

// disk identifies a mounted disk. Files can only be swapped within one.
type disk struct{ dev uint64 }

func diskOf(f *os.File) (disk, error) {
	st, err := stat(f)
	return disk{dev: uint64(st.Dev)}, err //nolint:gosec // only compared
}

// flushDisk asks the system to write everything to disk.
func flushDisk(*os.File) error { return unix.Sync() } //nolint:wrapcheck // callers add the path
