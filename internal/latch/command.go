package latch

import (
	"bytes"
	"context"
	"encoding/binary"
	"errors"
	"os"
	"time"

	"ssh-latch.local/internal/local"
	"ssh-latch.local/internal/openssh"
)

func (b *broker) reserve() (int, string) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.now()
	if b.ctx.Err() != nil {
		return 0, "closed"
	}
	if b.active >= capacity {
		return 0, "busy (4/4)"
	}
	b.active++
	b.total++
	return b.total, ""
}

func (b *broker) execute(link *local.Link) {
	kind, cmd, err := local.Receive(link)
	if err != nil || kind != local.Command || len(cmd) == 0 || bytes.IndexByte(cmd, 0) >= 0 {
		link.Send(local.Rejected, []byte("invalid command"))
		return
	}
	number, reason := b.reserve()
	if reason != "" {
		link.Send(local.Rejected, []byte(reason))
		return
	}
	link.SetDeadline(time.Time{})
	ctx, cancel := context.WithCancel(b.ctx)
	defer cancel()
	stop := context.AfterFunc(ctx, func() { link.Close() })
	defer stop()
	result, body := b.command(ctx, cancel, number, string(cmd), link)
	b.mu.Lock()
	b.active--
	switch result {
	case local.Exit:
		b.finished++
		b.event("#%d finished  exit %d  %d/%d active", number, binary.BigEndian.Uint32(body), b.active, capacity)
	case local.Rejected:
		b.event("#%d refused  %d/%d active", number, b.active, capacity)
	default:
		b.interrupted++
		b.event("#%d interrupted  %d/%d active", number, b.active, capacity)
	}
	b.mu.Unlock()
	link.SetWriteDeadline(time.Now().Add(local.Handshake))
	link.Send(result, body)
}

type pipes struct {
	ssh, local [3]*os.File
}

func (p *pipes) close() {
	for _, group := range [][3]*os.File{p.ssh, p.local} {
		for _, f := range group {
			if f != nil {
				f.Close()
			}
		}
	}
}

func (p *pipes) open() error {
	for i := range p.ssh {
		r, w, err := os.Pipe()
		if err != nil {
			return err
		}
		if i == 0 {
			p.ssh[i], p.local[i] = r, w
		} else {
			p.ssh[i], p.local[i] = w, r
		}
	}
	return nil
}

// Only one input frame may be outstanding. Keep reading the socket while
// the remote command is blocked so helper death still cancels its channel.
func receiveInput(link *local.Link, w *os.File, cancel context.CancelFunc) {
	input := make(chan []byte, 1)
	defer close(input)
	go func() {
		defer w.Close()
		for data := range input {
			if data == nil {
				return
			}
			if _, err := w.Write(data); err != nil {
				return
			}
			if link.Send(local.InputCredit, nil) != nil {
				return
			}
		}
	}()
	ended := false
	for {
		k, data, err := local.Receive(link)
		if err != nil || ended {
			cancel()
			return
		}
		switch k {
		case local.Stdin:
			if len(data) == 0 {
				cancel()
				return
			}
		case local.End:
			data = nil
			ended = true
		default:
			cancel()
			return
		}
		select {
		case input <- data:
		default:
			cancel()
			return
		}
	}
}

func (b *broker) command(ctx context.Context, cancel context.CancelFunc, n int, cmd string, link *local.Link) (byte, []byte) {
	var p pipes
	defer p.close()
	if err := p.open(); err != nil {
		return local.Rejected, []byte("stream setup failed")
	}
	c, err := openssh.Connect(ctx, b.path, b.pid)
	if err != nil {
		if ctx.Err() == nil {
			b.stop(errors.New("master unavailable"))
		}
		return local.Rejected, []byte("master unavailable")
	}
	defer c.Close()
	// A helper that disappeared during the SSH handshake cannot confirm
	// readiness. No input is read or session request sent before this point.
	link.SetDeadline(time.Now().Add(local.Handshake))
	if link.Send(local.Ready, nil) != nil {
		return local.Rejected, []byte("helper unavailable")
	}
	k, data, err := local.Receive(link)
	if err != nil || k != local.Ready || len(data) != 0 {
		return local.Rejected, []byte("helper unavailable")
	}
	link.SetDeadline(time.Time{})
	go receiveInput(link, p.local[0], cancel)
	output := make(chan error, 2)
	for i, kind := range []byte{local.Stdout, local.Stderr} {
		go func() {
			err := link.Stream(kind, p.local[i+1])
			if err != nil {
				cancel()
			}
			output <- err
		}()
	}
	b.mu.Lock()
	b.now()
	if b.ctx.Err() != nil || ctx.Err() != nil {
		b.mu.Unlock()
		return local.Rejected, []byte("closed")
	}
	b.event("#%d started  %d/%d active", n, b.active, capacity)
	b.mu.Unlock()
	status, err := c.Run(cmd, p.ssh)
	c.Close()
	if errors.Is(err, openssh.ErrRefused) {
		return local.Rejected, []byte("channel refused")
	}
	if err != nil {
		if errors.Is(err, openssh.ErrProtocol) {
			b.stop(err)
		}
		return local.Unknown, nil
	}
	result := binary.BigEndian.AppendUint32(nil, uint32(status))
	for range 2 {
		select {
		case err := <-output:
			if err != nil {
				return local.Incomplete, result
			}
		case <-ctx.Done():
			return local.Incomplete, result
		}
	}
	return local.Exit, result
}
