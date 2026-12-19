package postgres

import (
	"github.com/sirupsen/logrus"
	"golang.org/x/sys/unix"
)

func detectMemoryMB() int {
	bytes, err := unix.SysctlUint64("hw.memsize")
	if err != nil {
		logrus.Debugf("cannot read hw.memsize: %v", err)
		return 0
	}
	return int(bytes >> 20)
}
