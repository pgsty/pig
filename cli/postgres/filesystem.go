package postgres

import (
	"errors"
	"math"
	"math/bits"
	"os"
	"os/exec"
	"path/filepath"
	"strings"

	"golang.org/x/sys/unix"
)

// A successful zero means a positive capacity smaller than one GiB.
func detectDiskGB(path string) (int, error) {
	for {
		var fs unix.Statfs_t
		err := unix.Statfs(path, &fs)
		if err == nil {
			blockSize := statfsBlockSize(&fs)
			if fs.Blocks == 0 || blockSize == 0 {
				return 0, errors.New("filesystem reported zero capacity")
			}
			return diskSizeGB(fs.Blocks, blockSize), nil
		}
		// PGDATA may not exist yet. Other errors don't identify its filesystem.
		parent := filepath.Dir(path)
		if !os.IsNotExist(err) || parent == path {
			return 0, err
		}
		path = parent
	}
}

func diskSizeGB(blocks, blockSize uint64) int {
	// Large virtual volumes can exceed uint64 in bytes while still fitting in GiB.
	const gib = 1 << 30
	hi, lo := bits.Mul64(blocks, blockSize)
	if hi >= gib {
		return math.MaxInt
	}
	gb, _ := bits.Div64(hi, lo, gib)
	return int(min(gb, math.MaxInt))
}

func dfMountAndFSAs(dbsu, path string) (string, string) {
	out, err := forkDBSUCommandOutput(dbsu, []string{"df", "-T", path})
	if err != nil {
		return "", ""
	}
	return parseFilesystemProbe(out)
}

// Only fork and clone need the mount point and type from df -T.
func parseFilesystemProbe(out string) (mount, fsType string) {
	lines := strings.Split(strings.TrimSpace(out), "\n")
	if len(lines) < 2 {
		return "", ""
	}
	fields := strings.Fields(lines[len(lines)-1])
	if len(fields) < 7 {
		return "", ""
	}
	return strings.Join(fields[6:], " "), fields[1]
}

var xfsInfoOutput = func(bin, mount string) ([]byte, error) {
	return exec.Command(bin, mount).Output()
}
