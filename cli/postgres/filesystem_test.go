package postgres

import (
	"errors"
	"math"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
)

func TestParseFilesystemProbe(t *testing.T) {
	const header = "Filesystem Type 1K-blocks Used Available Use% Mounted on\n"
	for _, tc := range []struct{ row, mount, fsType string }{
		{"/dev/sdb1 xfs 104857600 1024 104856576 1% /pg", "/pg", "xfs"},
		{"remote fuse - - - - /pg data", "/pg data", "fuse"},
		{"/dev/sdc1 41943040 1024 41942016 1% /pg", "", ""},
		{"", "", ""},
	} {
		mount, fsType := parseFilesystemProbe(header + tc.row)
		if mount != tc.mount || fsType != tc.fsType {
			t.Errorf("df row %q yielded mount=%q type=%q", tc.row, mount, fsType)
		}
	}
}

func TestDiskSizeGB(t *testing.T) {
	for _, tc := range []struct {
		blocks, blockSize uint64
		want              int
	}{
		{1952758600, 4096, 7449}, // APFS, discard fractional GiB.
		{41943040, 1024, 40},
		{1<<30 - 1, 1, 0},
		{1 << 30, 1, 1},
		{1 << 52, 4096, int(min(uint64(1)<<34, math.MaxInt))}, // 16 EiB.
		{math.MaxUint64, 1 << 30, math.MaxInt},
		{math.MaxUint64, math.MaxUint64, math.MaxInt},
		{0, 4096, 0},
	} {
		if got := diskSizeGB(tc.blocks, tc.blockSize); got != tc.want {
			t.Errorf("diskSizeGB(%d, %d) = %d, want %d", tc.blocks, tc.blockSize, got, tc.want)
		}
	}
}

func TestDetectDiskGBFallsBackToExistingParent(t *testing.T) {
	parent := t.TempDir()
	out, err := exec.Command("df", "-Pk", parent).Output()
	if errors.Is(err, exec.ErrNotFound) {
		t.Skip("df unavailable for independent capacity check")
	}
	if err != nil {
		t.Fatal(err)
	}
	_, row, _ := strings.Cut(string(out), "\n")
	fields := strings.Fields(row)
	if len(fields) < 6 {
		t.Fatalf("unexpected df -Pk output: %q", out)
	}
	kb, err := strconv.ParseUint(fields[1], 10, 64)
	if err != nil {
		t.Fatal(err)
	}
	want := int(kb / (1024 * 1024))
	for _, path := range []string{parent, filepath.Join(parent, "missing", "pg data")} {
		if got, err := detectDiskGB(path); err != nil || got != want {
			t.Errorf("capacity of %q = %dGB (%v), df reports %dGB", path, got, err, want)
		}
	}
}

func TestDetectDiskGBRejectsInvalidParent(t *testing.T) {
	file := filepath.Join(t.TempDir(), "file")
	if err := os.WriteFile(file, nil, 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := detectDiskGB(filepath.Join(file, "data")); err == nil {
		t.Fatal("invalid parent silently accepted")
	}
}
