package projfs

import "golang.org/x/sys/unix"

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
