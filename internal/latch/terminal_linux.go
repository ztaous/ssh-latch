package latch

import "golang.org/x/sys/unix"

const getTermios = unix.TCGETS

func restoreTerminal(fd int, state *unix.Termios) error {
	if err := unix.IoctlSetTermios(fd, unix.TCSETS, state); err != nil {
		return err
	}
	return unix.IoctlSetInt(fd, unix.TCFLSH, unix.TCIFLUSH)
}
