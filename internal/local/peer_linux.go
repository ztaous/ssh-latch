package local

import (
	"os"

	"golang.org/x/sys/unix"
)

func sameUID(fd int) bool {
	u, err := unix.GetsockoptUcred(fd, unix.SOL_SOCKET, unix.SO_PEERCRED)
	return err == nil && int(u.Uid) == os.Geteuid()
}

const elapsedClock = unix.CLOCK_BOOTTIME
