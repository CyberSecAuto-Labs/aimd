package engine

import "github.com/CyberSecAuto-Labs/aimd/internal/projfs"

// FailSwap makes the disk look as if it could not swap files.
func (e *Engine) FailSwap(err error) {
	e.canSwap = func(*projfs.Dir, []string) error { return err }
}

// BeforeOpen runs f after Forget found the project and before it opens the folder.
func BeforeOpen(e *Engine, f func()) { e.beforeOpen = f }
