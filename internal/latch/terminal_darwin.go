package latch

import "golang.org/x/sys/unix"

const getTermios = unix.TIOCGETA

func restoreTerminal(fd int, state *unix.Termios) error {
	// TIOCSETAF waits for terminal output, which may be suspended.
	if err := unix.IoctlSetTermios(fd, unix.TIOCSETA, state); err != nil {
		return err
	}
	return unix.IoctlSetPointerInt(fd, unix.TIOCFLUSH, 1)
}
