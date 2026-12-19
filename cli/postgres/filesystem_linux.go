package postgres

import "golang.org/x/sys/unix"

func statfsBlockSize(fs *unix.Statfs_t) uint64 {
	// Linux counts blocks in f_frsize units. f_bsize can be the preferred I/O size.
	if fs.Frsize > 0 {
		return uint64(fs.Frsize)
	}
	return uint64(max(fs.Bsize, 0))
}
