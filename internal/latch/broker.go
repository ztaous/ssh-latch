package latch

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"net"
	"os"
	"os/signal"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"golang.org/x/sys/unix"

	"ssh-latch.local/internal/local"
)

const capacity = 4

var (
	closed  = errors.New("closed by operator")
	expired = errors.New("expired")
)

type broker struct {
	ctx                                  context.Context
	stop                                 context.CancelCauseFunc
	elapsed                              func() (time.Duration, error)
	done                                 chan struct{}
	alias, path                          string
	control                              os.FileInfo
	pid                                  int
	mu                                   sync.Mutex
	dest                                 string
	start, end                           time.Duration
	warned                               bool
	active, total, finished, interrupted int
	events                               chan string
}

func Open(alias string, duration time.Duration, config string) error {
	tty := int(os.Stdin.Fd())
	if group, err := unix.IoctlGetInt(tty, unix.TIOCGPGRP); err != nil || group != unix.Getpgrp() {
		return errors.New("open requires a foreground terminal")
	}
	root, err := local.Root(true)
	if err != nil {
		return err
	}
	shared, err := local.Maintenance(root, true)
	if err != nil {
		return errors.New("installation in progress or unavailable")
	}
	defer shared.Close()
	paths := local.At(root, local.ID(alias))
	lock, err := paths.Lock()
	if err != nil {
		return fmt.Errorf("%s is already open or unavailable", alias)
	}
	defer lock.Close()
	path, err := paths.NewMaster()
	if err != nil {
		return err
	}
	dir := filepath.Dir(path)
	session, err := os.Lstat(dir)
	if err != nil {
		return err
	}
	defer func() {
		if current, err := os.Lstat(dir); err == nil && os.SameFile(session, current) {
			unix.Rmdir(dir)
		}
	}()
	ctx, stop := context.WithCancelCause(context.Background())
	b := &broker{ctx: ctx, stop: stop, elapsed: local.Elapsed, alias: alias, path: path, done: make(chan struct{}), events: make(chan string, 64)}
	defer stop(closed)
	signals := make(chan os.Signal, 1)
	signal.Notify(signals, os.Interrupt, unix.SIGTERM, unix.SIGHUP, unix.SIGTSTP)
	defer signal.Stop(signals)
	go func() {
		select {
		case <-signals:
			stop(closed)
		case <-ctx.Done():
		}
	}()
	operator, err := b.listen(paths.Operator, false)
	if err != nil {
		return err
	}
	defer operator()
	defer close(b.done)
	err = b.run(paths.Agent, duration, config, tty)
	if errors.Is(err, closed) || errors.Is(err, expired) {
		return nil
	}
	return err
}

func (b *broker) run(agent string, duration time.Duration, config string, tty int) error {
	cleanup, err := b.launch(config, tty)
	if cleanup != nil {
		cleanup = sync.OnceFunc(cleanup)
		defer cleanup()
	}
	if err != nil {
		return err
	}
	now, err := b.elapsed()
	if err != nil || duration <= 0 || now+duration <= now {
		return errors.New("invalid deadline")
	}
	b.mu.Lock()
	b.start, b.end = now, now+duration
	b.warned = duration <= 5*time.Minute
	b.mu.Unlock()
	if b.ctx.Err() != nil {
		return context.Cause(b.ctx)
	}
	shutdown, err := b.listen(agent, true)
	if err != nil {
		return err
	}
	displayDone := make(chan struct{})
	go func() {
		defer close(displayDone)
		fmt.Printf("OPEN  %s  %s\nShared access · opened %s · expires %s\nType \"extend 30m\" to add time. Ctrl+C closes the latch.\n",
			b.alias, b.dest, time.Now().Format("15:04:05"), deadline(duration))
		for event := range b.events {
			fmt.Println(event)
		}
	}()
	go b.input()
	timer := time.NewTicker(250 * time.Millisecond)
	defer timer.Stop()
	for b.ctx.Err() == nil {
		select {
		case <-timer.C:
			b.mu.Lock()
			b.now()
			b.mu.Unlock()
		case <-b.ctx.Done():
		}
	}
	// Tear down SSH before waiting on a potentially slow local client.
	cleanup()
	shutdown()
	now, _ = b.elapsed()
	b.mu.Lock()
	b.event("Closed %s (%s, %s) after %s. Completed: %d. Interrupted: %d.", b.alias, b.dest, context.Cause(b.ctx), (now - b.start).Round(time.Second), b.finished, b.interrupted)
	if b.interrupted > 0 {
		b.event("Remote processes may continue. Verify their state before retrying.")
	}
	close(b.events)
	b.mu.Unlock()
	select {
	case <-displayDone:
	case <-time.After(250 * time.Millisecond):
	}
	return context.Cause(b.ctx)
}

func deadline(remaining time.Duration) string {
	return time.Now().Add(remaining).Format("2006-01-02 15:04:05 MST")
}

func (b *broker) event(format string, args ...any) {
	line := time.Now().Format("15:04:05") + "  " + fmt.Sprintf(format, args...)
	select {
	case b.events <- line:
	default:
	}
}

// now runs under mu on every admission, dispatch and extension.
func (b *broker) now() time.Duration {
	now, err := b.elapsed()
	if err != nil {
		b.stop(err)
	} else if b.end != 0 && now >= b.end {
		b.stop(expired)
	} else if b.ctx.Err() == nil && !b.warned && now < b.end && b.end-now <= 5*time.Minute {
		b.warned = true
		b.event("5 minutes left")
	}
	return now
}

func (b *broker) input() {
	scanner := bufio.NewScanner(os.Stdin)
	for scanner.Scan() {
		b.extend(scanner.Text())
		if b.ctx.Err() != nil {
			return
		}
	}
	b.stop(closed)
}

func (b *broker) extend(line string) {
	s, ok := strings.CutPrefix(line, "extend ")
	d, err := Duration(s)
	b.mu.Lock()
	defer b.mu.Unlock()
	now := b.now()
	if b.ctx.Err() != nil {
		return
	}
	if !ok || err != nil || b.end+d <= b.end {
		b.event("Expected: extend <duration> (for example, extend 30m)")
	} else {
		b.end += d
		b.warned = b.end-now <= 5*time.Minute
		b.event("Extended until %s", deadline(b.end-now))
	}
}

func sameSocket(path string, socket os.FileInfo) bool {
	current, err := os.Lstat(path)
	return err == nil && socket != nil && current.Mode()&os.ModeSocket != 0 && os.SameFile(socket, current)
}

func (b *broker) listen(path string, agent bool) (func(), error) {
	l, err := local.Listen(path)
	if err != nil {
		return nil, err
	}
	l.SetUnlinkOnClose(false)
	socket, err := os.Lstat(path)
	if err != nil || socket.Mode()&os.ModeSocket == 0 {
		l.Close()
		return nil, errors.New("cannot verify local listener")
	}
	var wg sync.WaitGroup
	limit := make(chan struct{}, 16)
	wg.Add(1)
	go func() {
		defer wg.Done()
		for {
			c, err := l.AcceptUnix()
			if err != nil {
				if !errors.Is(err, net.ErrClosed) {
					b.stop(errors.New("local listener failed"))
				}
				return
			}
			select {
			case limit <- struct{}{}:
			default:
				c.Close()
				continue
			}
			wg.Add(1)
			go func() {
				defer wg.Done()
				defer func() { <-limit }()
				defer c.Close()
				if !local.SameUser(c) {
					return
				}
				link := &local.Link{UnixConn: c}
				if agent {
					stop := context.AfterFunc(b.ctx, func() { link.Close() })
					defer stop()
				}
				link.SetDeadline(time.Now().Add(local.Handshake))
				if link.Greet() != nil || link.Send(local.Hello, []byte(local.Version)) != nil {
					return
				}
				op, alias, err := local.Receive(link)
				if err != nil {
					return
				}
				if agent {
					if op == local.Exec && string(alias) == b.alias {
						b.execute(link)
					}
				} else if string(alias) == b.alias || (op == local.Status && len(alias) == 0) {
					b.manage(link, op)
				}
			}()
		}
	}()
	return func() {
		if sameSocket(path, socket) {
			unix.Unlink(path)
		}
		l.Close()
		wg.Wait()
	}, nil
}

func (b *broker) manage(l *local.Link, op byte) {
	switch op {
	case local.Close:
		b.stop(closed)
		<-b.done
		l.Send(local.Report, []byte("Closed "+b.alias))
	case local.Status:
		b.mu.Lock()
		now := b.now()
		state, until := "opening", "-"
		if b.ctx.Err() != nil {
			state = "closing"
		} else if b.end != 0 {
			state = "open"
			until = deadline(b.end - now)
		}
		line := fmt.Sprintf("%s  %s  %s  expires %s  %d/%d active", b.alias, b.dest, state, until, b.active, capacity)
		b.mu.Unlock()
		l.Send(local.Report, []byte(line))
	}
}
