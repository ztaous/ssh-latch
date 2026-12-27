package openssh

import (
	"bytes"
	"context"
	"encoding/binary"
	"errors"
	"io"
	"net"
	"os"
	"time"

	"golang.org/x/sys/unix"
)

// OpenSSH PROTOCOL.mux v4, passenger sessions only. The wire encoding of
// the session flags in mux.c is uint32 even where the document says bool.
const (
	hello      = 1
	newSession = 0x10000002
	aliveCheck = 0x10000004
	denied     = 0x80000002
	failure    = 0x80000003
	exitStatus = 0x80000004
	alive      = 0x80000005
	opened     = 0x80000006

	MaxCommand = 64 << 10
	maxPacket  = 256 << 10
)

var (
	ErrProtocol = errors.New("invalid OpenSSH control reply")
	ErrRefused  = errors.New("OpenSSH refused the channel")
	order       = binary.BigEndian
)

type Control struct {
	conn *net.UnixConn
	stop func() bool
}

func (c *Control) Close() {
	c.stop()
	c.conn.Close()
}

func words(values ...uint32) []byte {
	var b []byte
	for _, v := range values {
		b = order.AppendUint32(b, v)
	}
	return b
}

func (c *Control) send(body []byte) error {
	_, err := c.conn.Write(append(words(uint32(len(body))), body...))
	return err
}

func packet(r io.Reader) ([]byte, error) {
	var header [4]byte
	if _, err := io.ReadFull(r, header[:]); err != nil {
		return nil, err
	}
	n := order.Uint32(header[:])
	if n < 8 || n > maxPacket {
		return nil, ErrProtocol
	}
	data := make([]byte, n)
	_, err := io.ReadFull(r, data)
	return data, err
}

func greeting(data []byte) bool {
	rest, ok := bytes.CutPrefix(data, words(hello, 4))
	if !ok {
		return false
	}
	for len(rest) != 0 {
		for range 2 {
			if len(rest) < 4 {
				return false
			}
			n := order.Uint32(rest)
			if n > uint32(len(rest)-4) {
				return false
			}
			rest = rest[4+n:]
		}
	}
	return true
}

func Connect(ctx context.Context, path string, pid int) (*Control, error) {
	d := net.Dialer{Timeout: 2 * time.Second}
	conn, err := d.DialContext(ctx, "unix", path)
	if err != nil {
		return nil, err
	}
	c := &Control{conn.(*net.UnixConn), context.AfterFunc(ctx, func() { conn.Close() })}
	if err := c.check(pid); err != nil {
		c.Close()
		return nil, err
	}
	return c, nil
}

func (c *Control) check(pid int) error {
	if err := c.conn.SetDeadline(time.Now().Add(3 * time.Second)); err != nil {
		return err
	}
	if err := c.send(words(hello, 4)); err != nil {
		return err
	}
	reply, err := packet(c.conn)
	if err != nil {
		return err
	}
	if !greeting(reply) {
		return ErrProtocol
	}
	if err := c.send(words(aliveCheck, 1)); err != nil {
		return err
	}
	reply, err = packet(c.conn)
	if err != nil {
		return err
	}
	if !bytes.Equal(reply, words(alive, 1, uint32(pid))) {
		return ErrProtocol
	}
	return nil
}

// Run takes ownership of the three stream ends, in stdin, stdout, stderr order.
func (c *Control) Run(command string, streams [3]*os.File) (int, error) {
	defer func() {
		for _, f := range streams {
			if f != nil {
				f.Close()
			}
		}
	}()
	if len(command) == 0 || len(command) > MaxCommand || bytes.IndexByte([]byte(command), 0) >= 0 {
		return 0, ErrProtocol
	}
	if err := c.conn.SetDeadline(time.Now().Add(3 * time.Second)); err != nil {
		return 0, err
	}
	req := words(newSession, 2, 0, 0, 0, 0, 0, 0xffffffff, 0, uint32(len(command)))
	if err := c.send(append(req, command...)); err != nil {
		return 0, err
	}
	for i, f := range streams {
		_, _, err := c.conn.WriteMsgUnix([]byte{0}, unix.UnixRights(int(f.Fd())), nil)
		if err != nil {
			return 0, err
		}
		f.Close()
		streams[i] = nil
	}
	// Channel confirmation needs a server round trip, unlike the local
	// control handshake. Remove this deadline once the session is open.
	if err := c.conn.SetReadDeadline(time.Now().Add(time.Minute)); err != nil {
		return 0, err
	}
	reply, err := packet(c.conn)
	if err != nil {
		return 0, err
	}
	if order.Uint32(reply[4:]) != 2 {
		return 0, ErrProtocol
	}
	switch order.Uint32(reply) {
	case denied, failure:
		if len(reply) < 12 || order.Uint32(reply[8:]) != uint32(len(reply)-12) {
			return 0, ErrProtocol
		}
		return 0, ErrRefused
	case opened:
		if len(reply) != 12 {
			return 0, ErrProtocol
		}
	default:
		return 0, ErrProtocol
	}
	id := order.Uint32(reply[8:])
	if err := c.conn.SetDeadline(time.Time{}); err != nil {
		return 0, err
	}
	reply, err = packet(c.conn)
	if err != nil {
		return 0, err
	}
	if len(reply) != 12 || !bytes.Equal(reply[:8], words(exitStatus, id)) {
		return 0, ErrProtocol
	}
	status := int(order.Uint32(reply[8:]))
	// OpenSSH closes the channel after the single exit status. Even an
	// incomplete extra packet violates that sequence.
	var extra [1]byte
	if _, err := io.ReadFull(c.conn, extra[:]); err == nil {
		return status, ErrProtocol
	} else if err != io.EOF {
		return status, err
	}
	return status, nil
}
