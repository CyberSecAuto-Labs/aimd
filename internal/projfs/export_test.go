package projfs

import "os"

// Flush is flush.
func Flush(f *os.File) error { return flush(f) }

// FailExchange makes every swap in d fail with err.
func (d *Dir) FailExchange(err error) {
	d.exchange = func(int, string, int, string) error { return err }
}

// MountAt makes d believe that another disk is mounted at the folder path.
func (d *Dir) MountAt(path string) {
	ask := d.diskOf
	d.diskOf = func(f *os.File) (disk, error) {
		at, err := ask(f)
		if f.Name() == path {
			at.dev++
		}
		return at, err
	}
}

// BeforeExchange runs f once, at the last moment before two files change places.
func (d *Dir) BeforeExchange(f func()) {
	swap := d.exchange
	d.exchange = func(fromDir int, from string, toDir int, to string) error {
		if f != nil {
			f()
			f = nil
		}
		return swap(fromDir, from, toDir, to)
	}
}
