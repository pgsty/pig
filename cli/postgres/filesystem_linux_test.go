package postgres

import (
	"testing"

	"golang.org/x/sys/unix"
)

func TestStatfsBlockSize(t *testing.T) {
	fs := unix.Statfs_t{Bsize: 1 << 20, Frsize: 4096, Blocks: 20 << 18}
	if got := diskSizeGB(fs.Blocks, statfsBlockSize(&fs)); got != 20 {
		t.Fatalf("filesystem size = %dGB, want 20GB using f_frsize", got)
	}
	fs.Frsize = 0
	if got := statfsBlockSize(&fs); got != 1<<20 {
		t.Fatalf("missing fragment size, got block size %d", got)
	}
	fs.Bsize = 0
	if got := statfsBlockSize(&fs); got != 0 {
		t.Fatalf("invalid block size yielded %d", got)
	}
}
