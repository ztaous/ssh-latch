package local

import (
	"encoding/binary"
	"errors"
	"io"
	"net"
	"sync"
	"time"

	"golang.org/x/sys/unix"
)

func Elapsed() (time.Duration, error) {
	var ts unix.Timespec
	err := unix.ClockGettime(elapsedClock, &ts)
	return time.Duration(ts.Nano()), err
}

const (
	Handshake      = 3 * time.Second
	Version        = "ssh-latch/3"
	Hello     byte = iota
	Exec
	Status
	Close
	Command
	Ready
	InputCredit
	Stdin
	End
	Stdout
	Stderr
	Exit
	Rejected
	Unknown
	Incomplete
	Report
)

var ErrProtocol = errors.New("incompatible or invalid local message")

type Link struct {
	*net.UnixConn
	write sync.Mutex
}

func Dial(path string) (*Link, error) {
	if err := socket(path); err != nil {
		return nil, err
	}
	c, err := net.DialTimeout("unix", path, Handshake)
	if err != nil {
		return nil, err
	}
	l := &Link{UnixConn: c.(*net.UnixConn)}
	if !SameUser(l.UnixConn) {
		l.Close()
		return nil, errors.New("unexpected broker identity")
	}
	l.SetDeadline(time.Now().Add(Handshake))
	if err := l.Send(Hello, []byte(Version)); err != nil {
		l.Close()
		return nil, err
	}
	if err := l.Greet(); err != nil {
		l.Close()
		return nil, err
	}
	return l, nil
}

func (l *Link) Greet() error {
	k, data, err := Receive(l)
	if err != nil || k != Hello || string(data) != Version {
		return ErrProtocol
	}
	return nil
}

func (l *Link) Send(kind byte, data []byte) error {
	if len(data) > 64<<10 {
		return ErrProtocol
	}
	l.write.Lock()
	defer l.write.Unlock()
	header := binary.BigEndian.AppendUint32([]byte{kind}, uint32(len(data)))
	if _, err := l.Write(header); err != nil {
		return err
	}
	if len(data) == 0 {
		return nil
	}
	_, err := l.Write(data)
	return err
}

func Receive(r io.Reader) (byte, []byte, error) {
	var h [5]byte
	if _, err := io.ReadFull(r, h[:]); err != nil {
		return 0, nil, err
	}
	n := binary.BigEndian.Uint32(h[1:])
	if n > 64<<10 {
		return 0, nil, ErrProtocol
	}
	data := make([]byte, n)
	_, err := io.ReadFull(r, data)
	return h[0], data, err
}

func (l *Link) Stream(kind byte, r io.Reader) error {
	b := make([]byte, 32<<10)
	for {
		n, err := r.Read(b)
		if n > 0 {
			if sendErr := l.Send(kind, b[:n]); sendErr != nil {
				return sendErr
			}
		}
		if err == io.EOF {
			return nil
		}
		if err != nil {
			return err
		}
	}
}
