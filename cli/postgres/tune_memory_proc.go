//go:build !darwin

package postgres

import (
	"os"
	"strconv"
	"strings"

	"github.com/sirupsen/logrus"
)

func detectMemoryMB() int {
	out, err := os.ReadFile("/proc/meminfo")
	if err != nil {
		logrus.Debugf("cannot read /proc/meminfo: %v", err)
		return 0
	}
	return parseMeminfoTotalMB(string(out))
}

func parseMeminfoTotalMB(info string) int {
	for line := range strings.Lines(info) {
		fields := strings.Fields(line)
		if len(fields) == 3 && fields[0] == "MemTotal:" && fields[2] == "kB" {
			kb, err := strconv.ParseUint(fields[1], 10, 64)
			if err == nil {
				return int(kb / 1024)
			}
		}
	}
	return 0
}
