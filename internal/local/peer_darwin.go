package local

import (
	"os"

	"golang.org/x/sys/unix"
)

func sameUID(fd int) bool {
	u, err := unix.GetsockoptXucred(fd, unix.SOL_LOCAL, unix.LOCAL_PEERCRED)
	return err == nil && int(u.Uid) == os.Geteuid()
}

const elapsedClock = unix.CLOCK_MONOTONIC
