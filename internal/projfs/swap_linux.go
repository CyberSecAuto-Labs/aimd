package projfs

import (
	"time"

	"golang.org/x/sys/unix"
)

// clockStep is how coarse file times are: Linux stamps files with the time of the
// last timer tick, up to 10 ms ago.
const clockStep = 10 * time.Millisecond

// exchange puts two files in each other's place in a single step.
func exchange(fromDir int, from string, toDir int, to string) error {
	return unix.Renameat2(fromDir, from, toDir, to, unix.RENAME_EXCHANGE) //nolint:wrapcheck // callers add the path
}

// moveNew renames a file in a single step and refuses to overwrite anything.
func moveNew(fromDir int, from string, toDir int, to string) error {
	return unix.Renameat2(fromDir, from, toDir, to, unix.RENAME_NOREPLACE) //nolint:wrapcheck // callers add the path
}
