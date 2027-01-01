package engine

import (
	"os"
	"syscall"
)

// inode identifies a folder on its disk. The number of the disk itself is not used:
// it can change with every restart of the computer.
func inode(fi os.FileInfo) uint64 {
	st, ok := fi.Sys().(*syscall.Stat_t)
	if !ok {
		return 0
	}
	return st.Ino
}
