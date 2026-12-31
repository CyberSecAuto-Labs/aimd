package projfs

// FailExchange makes every swap in d fail with err.
func (d *Dir) FailExchange(err error) {
	d.exchange = func(int, string, int, string) error { return err }
}

// SetBeforeSharedSwap runs f before each swap of EditShared.
func SetBeforeSharedSwap(f func()) (undo func()) {
	beforeSharedSwap = f
	return func() { beforeSharedSwap = func() {} }
}
