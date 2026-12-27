package latch

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"os/signal"
	"syscall"
	"time"

	"golang.org/x/sys/unix"

	"ssh-latch.local/internal/openssh"
)

// Guard runs in the master's private process group. File 3 has exactly
// one writer, in the broker. File 4 reports readiness before ssh starts.
func Guard() int {
	if unix.Getpgrp() != os.Getpid() {
		return 1
	}
	life, ready := os.NewFile(3, "lifetime"), os.NewFile(4, "ready")
	if life == nil || ready == nil {
		return 1
	}
	for _, pipe := range []*os.File{life, ready} {
		if info, err := pipe.Stat(); err != nil || info.Mode()&os.ModeNamedPipe == 0 {
			return 1
		}
	}
	tty := int(os.Stdin.Fd())
	state, err := unix.IoctlGetTermios(tty, getTermios)
	if err != nil {
		return 1
	}
	// During authentication the terminal sends job control signals to this group.
	signal.Ignore(unix.SIGTTOU)
	interrupt := make(chan os.Signal, 1)
	signal.Notify(interrupt, unix.SIGTSTP, unix.SIGHUP, os.Interrupt)
	lost := make(chan struct{})
	go func() {
		var b [1]byte
		io.ReadFull(life, b[:])
		close(lost)
	}()
	if _, err := ready.Write([]byte{1}); err != nil {
		return 1
	}
	ready.Close()
	select {
	case <-interrupt:
	case <-lost:
	}
	// The broker normally reclaims the terminal before closing the pipe.
	// If it died during a prompt, restore echo before terminating the group.
	if group, err := unix.IoctlGetInt(tty, unix.TIOCGPGRP); err != nil || group <= 0 || group == unix.Getpgrp() {
		restoreTerminal(tty, state)
	}
	unix.Kill(0, unix.SIGKILL)
	return 1
}

type child struct {
	process *os.Process
	done    chan struct{}
}

func start(cmd *exec.Cmd, stop context.CancelCauseFunc, reason string) (*child, error) {
	if err := cmd.Start(); err != nil {
		return nil, err
	}
	c := &child{cmd.Process, make(chan struct{})}
	go func() {
		cmd.Wait()
		stop(errors.New(reason))
		close(c.done)
	}()
	return c, nil
}

func (c *child) terminate() {
	c.process.Signal(unix.SIGTERM)
	select {
	case <-c.done:
	case <-time.After(500 * time.Millisecond):
		c.process.Kill()
		<-c.done
	}
}

func (b *broker) terminateMaster(master *child) {
	// OpenSSH unlinks ControlPath on SIGTERM. Do not let it remove a
	// replacement when the runtime tree has changed.
	if !sameSocket(b.path, b.control) {
		master.process.Kill()
		<-master.done
		return
	}
	master.terminate()
	if sameSocket(b.path, b.control) {
		unix.Unlink(b.path)
	}
}

func supervise(ctx context.Context, stop context.CancelCauseFunc) (*child, *os.File, error) {
	exe, err := os.Executable()
	if err != nil {
		return nil, nil, err
	}
	r, w, err := os.Pipe()
	if err != nil {
		return nil, nil, err
	}
	defer r.Close()
	ready, notify, err := os.Pipe()
	if err != nil {
		w.Close()
		return nil, nil, err
	}
	defer ready.Close()
	cmd := exec.Command(exe, "__guard")
	cmd.Stdin = os.Stdin
	cmd.ExtraFiles = []*os.File{r, notify}
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	guard, err := start(cmd, stop, "guard exited")
	notify.Close()
	if err != nil {
		w.Close()
		return nil, nil, err
	}
	ready.SetReadDeadline(time.Now().Add(3 * time.Second))
	var b [1]byte
	if _, err := io.ReadFull(ready, b[:]); err != nil || b[0] != 1 || ctx.Err() != nil {
		w.Close()
		guard.terminate()
		return nil, nil, errors.New("guard startup failed")
	}
	return guard, w, nil
}

func (b *broker) launch(config string, tty int) (func(), error) {
	state, err := unix.IoctlGetTermios(tty, getTermios)
	if err != nil {
		return nil, errors.New("cannot read terminal settings")
	}
	guard, life, err := supervise(b.ctx, b.stop)
	if err != nil {
		return nil, err
	}
	var master *child
	cleanup := func() {
		if master != nil {
			b.terminateMaster(master)
		}
		life.Close()
		select {
		case <-guard.done:
		case <-time.After(500 * time.Millisecond):
			guard.terminate()
		}
	}
	m, err := openssh.Prepare(b.ctx, b.alias, b.path, config, guard.process.Pid)
	if b.ctx.Err() != nil {
		return cleanup, context.Cause(b.ctx)
	}
	if err != nil {
		return cleanup, err
	}
	b.mu.Lock()
	b.dest = m.Destination
	b.mu.Unlock()
	opening := make(chan struct{})
	go func() {
		fmt.Printf("Opening %s (%s) ...\n", b.alias, b.dest)
		close(opening)
	}()
	select {
	case <-opening:
	case <-b.ctx.Done():
		return cleanup, context.Cause(b.ctx)
	}
	cmd := m.Command()
	cmd.Stdin, cmd.Stdout, cmd.Stderr = os.Stdin, os.Stdout, os.Stderr
	cmd.SysProcAttr = &syscall.SysProcAttr{Foreground: true, Ctty: tty, Pgid: guard.process.Pid}
	// Reclaiming the terminal from the authentication group requires
	// ignoring SIGTTOU while the broker is in the background.
	signal.Ignore(unix.SIGTTOU)
	defer signal.Reset(unix.SIGTTOU)
	master, err = start(cmd, b.stop, "SSH connection lost")
	if err == nil {
		b.pid = master.process.Pid
		err = b.waitReady()
	}
	if err != nil && master != nil {
		b.terminateMaster(master)
		master = nil
	}
	if restore := unix.IoctlSetPointerInt(tty, unix.TIOCSPGRP, unix.Getpgrp()); restore != nil {
		err = errors.New("could not reclaim terminal")
	}
	if restore := restoreTerminal(tty, state); restore != nil {
		err = errors.New("could not restore terminal settings")
	}
	return cleanup, err
}

func (b *broker) waitReady() error {
	tick := time.NewTicker(25 * time.Millisecond)
	defer tick.Stop()
	for {
		select {
		case <-b.ctx.Done():
			return context.Cause(b.ctx)
		case <-tick.C:
			socket, err := os.Lstat(b.path)
			if errors.Is(err, os.ErrNotExist) {
				continue
			}
			if err != nil || socket.Mode()&os.ModeSocket == 0 {
				return errors.New("invalid master socket")
			}
			c, err := openssh.Connect(b.ctx, b.path, b.pid)
			if err != nil {
				return errors.New("master readiness check failed")
			}
			c.Close()
			b.control = socket
			return nil
		}
	}
}
