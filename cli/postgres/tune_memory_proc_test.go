//go:build !darwin

package postgres

import "testing"

func TestParseMeminfoTotalMB(t *testing.T) {
	for _, tc := range []struct {
		info string
		want int
	}{
		{"MemAvailable: 4096 kB\nMemTotal:  1501844 kB\n", 1466},
		{"MemTotal:\t4294967296 kB", 4194304},
		{"MemTotal: 131072 kB", 128},
		{"MemFree: 1024 kB", 0},
		{"MemTotal: -1024 kB", 0},
		{"MemTotal: bad kB", 0},
		{"MemTotal: 4096 MB", 0},
	} {
		if got := parseMeminfoTotalMB(tc.info); got != tc.want {
			t.Errorf("parseMeminfoTotalMB(%q) = %d, want %d", tc.info, got, tc.want)
		}
	}
}
