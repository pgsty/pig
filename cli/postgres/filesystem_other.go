//go:build !linux

package postgres

import "golang.org/x/sys/unix"

func statfsBlockSize(fs *unix.Statfs_t) uint64 {
	return uint64(max(fs.Bsize, 0))
}
