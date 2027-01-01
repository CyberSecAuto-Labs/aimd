package projfs

import (
	"os"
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

// disk identifies a mount. Files can only be swapped within one, even if two mounts
// show the same disk.
type disk struct{ dev, mount uint64 }

func diskOf(f *os.File) (disk, error) {
	st, err := stat(f)
	if err != nil {
		return disk{}, err
	}
	at := disk{dev: st.Dev}
	var x unix.Statx_t
	err = unix.Statx(int(f.Fd()), "", unix.AT_EMPTY_PATH, unix.STATX_MNT_ID, &x)
	// Kernels before 5.8 do not tell the mount.
	if err == nil && x.Mask&unix.STATX_MNT_ID != 0 {
		at.mount = x.Mnt_id
	}
	return at, nil
}

// flushDisk writes everything on the file's disk.
func flushDisk(f *os.File) error { return unix.Syncfs(int(f.Fd())) } //nolint:wrapcheck // callers add the path
