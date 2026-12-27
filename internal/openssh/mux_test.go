package openssh

import (
	"bytes"
	"errors"
	"io"
	"net"
	"os"
	"path/filepath"
	"testing"
	"time"

	"golang.org/x/sys/unix"
)

func TestPrepare(t *testing.T) {
	file := filepath.Join(t.TempDir(), "config")
	for _, setting := range []string{
		"ProxyJump elsewhere", "ProxyCommand false", "StrictHostKeyChecking no",
		"StrictHostKeyChecking accept-new\n  UserKnownHostsFile known_hosts",
		"UserKnownHostsFile ~/.ssh/known_hosts second",
		`UserKnownHostsFile "  "`, `UserKnownHostsFile " /known"`,
		"GlobalKnownHostsFile keys",
		"SetEnv EXAMPLE=secret", "RemoteCommand date", "",
	} {
		config := "Host test-host\n  HostName localhost\n  User dev\n  Port 2022\n  " + setting + "\n"
		if err := os.WriteFile(file, []byte(config), 0600); err != nil {
			t.Fatal(err)
		}
		m, err := Prepare(t.Context(), "test-host", filepath.Join(t.TempDir(), "c"), file, 0)
		if setting == "" {
			if err != nil || m.Destination != "dev@localhost:2022" {
				t.Fatalf("destination %q: %v", m.Destination, err)
			}
		} else if err == nil {
			t.Errorf("accepted %s", setting)
		}
	}
}

func TestGreeting(t *testing.T) {
	basic := words(hello, 4)
	ext := append(words(hello, 4, 4), "info"...)
	if !greeting(basic) || !greeting(append(ext, words(0)...)) {
		t.Fatal("rejected valid greeting")
	}
	for _, b := range [][]byte{nil, words(hello, 3), ext, words(hello, 4, 0xffffffff)} {
		if greeting(b) {
			t.Errorf("accepted malformed greeting %x", b)
		}
	}
}

func scriptedControl(t *testing.T, eof bool, replies ...[]byte) *Control {
	t.Helper()
	fds, err := unix.Socketpair(unix.AF_UNIX, unix.SOCK_STREAM, 0)
	if err != nil {
		t.Fatal(err)
	}
	client := os.NewFile(uintptr(fds[0]), "client")
	defer client.Close()
	server := os.NewFile(uintptr(fds[1]), "server")
	t.Cleanup(func() { server.Close() })
	conn, err := net.FileConn(client)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { conn.Close() })
	if _, err := server.Write(bytes.Join(replies, nil)); err != nil {
		t.Fatal(err)
	}
	if eof {
		if err := unix.Shutdown(fds[1], unix.SHUT_WR); err != nil {
			t.Fatal(err)
		}
	} else {
		// A malformed reply must be rejected without waiting for the peer to close.
		timer := time.AfterFunc(2*time.Second, func() { conn.Close() })
		t.Cleanup(func() { timer.Stop() })
	}
	return &Control{conn: conn.(*net.UnixConn)}
}

func TestMasterReplies(t *testing.T) {
	greeting := words(8, hello, 4)
	for _, reply := range [][]byte{
		words(12, alive, 2, 42),
		words(12, alive, 1, 43),
		words(8, alive, 1),
		words(16, alive, 1, 42, 0),
	} {
		if err := scriptedControl(t, false, greeting, reply).check(42); !errors.Is(err, ErrProtocol) {
			t.Errorf("reply %x: %v", reply, err)
		}
	}
}

func TestSessionReplies(t *testing.T) {
	open := words(12, opened, 2, 7)
	exit := words(12, exitStatus, 7, 255)
	for _, tc := range []struct {
		name    string
		replies [][]byte
		eof     bool
		want    error
	}{
		{"complete", [][]byte{open, exit}, true, nil},
		{"refused", [][]byte{words(12, failure, 2, 0)}, false, ErrRefused},
		{"wrong request", [][]byte{words(12, opened, 1, 7), exit}, false, ErrProtocol},
		{"invalid refusal", [][]byte{words(12, denied, 2, 1)}, false, ErrProtocol},
		{"unsupported", [][]byte{words(8, 0x80000001, 2)}, false, ErrProtocol},
		{"wrong channel", [][]byte{open, words(12, exitStatus, 8, 0)}, false, ErrProtocol},
		{"no status", [][]byte{open}, true, io.EOF},
		{"duplicate status", [][]byte{open, exit, exit}, true, ErrProtocol},
		{"partial header after status", [][]byte{open, exit, exit[:1]}, false, ErrProtocol},
		{"header without body after status", [][]byte{open, exit, exit[:4]}, true, ErrProtocol},
		{"oversize", [][]byte{words(maxPacket + 1)}, false, ErrProtocol},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c := scriptedControl(t, tc.eof, tc.replies...)
			var streams [3]*os.File
			for i := range streams {
				f, err := os.OpenFile(os.DevNull, os.O_RDWR, 0)
				if err != nil {
					for _, opened := range streams[:i] {
						opened.Close()
					}
					t.Fatal(err)
				}
				streams[i] = f
			}
			status, err := c.Run("whoami", streams)
			if !errors.Is(err, tc.want) || err == nil && status != 255 {
				t.Fatalf("status %d, error %v; want %v", status, err, tc.want)
			}
		})
	}
}

func TestMatchAfterPinning(t *testing.T) {
	file := filepath.Join(t.TempDir(), "config")
	if err := os.WriteFile(file, []byte("Match user fixtureuser\n SetEnv EXAMPLE=secret\nHost test-host\n User fixtureuser\n"), 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := Prepare(t.Context(), "test-host", filepath.Join(t.TempDir(), "c"), file, 0); err == nil {
		t.Fatal("unchecked Match user")
	}
}

func FuzzPacket(f *testing.F) {
	f.Add(words(8, hello, 4))
	f.Add(words(maxPacket + 1))
	f.Fuzz(func(t *testing.T, b []byte) {
		if data, err := packet(bytes.NewReader(b)); err == nil {
			greeting(data)
		}
	})
}
