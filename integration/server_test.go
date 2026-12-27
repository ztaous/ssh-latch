package integration

import (
	"bytes"
	"crypto/ed25519"
	"crypto/rand"
	"encoding/pem"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"path/filepath"
	"sync/atomic"
	"testing"
	"time"

	"golang.org/x/crypto/ssh"
)

// This server has no shell. Each accepted exec request selects a fixture.
type server struct {
	config                     string
	attempts, logins, commands atomic.Int32
	delayNext                  atomic.Bool
	silent                     atomic.Bool
	started                    chan string
	release                    chan struct{}
}

func fixture(t *testing.T) *server {
	t.Helper()
	dir := t.TempDir()
	write := func(name string, data []byte) string {
		path := filepath.Join(dir, name)
		if err := os.WriteFile(path, data, 0600); err != nil {
			t.Fatal(err)
		}
		return path
	}
	key := func() (ssh.Signer, ed25519.PrivateKey) {
		_, k, err := ed25519.GenerateKey(rand.Reader)
		if err != nil {
			t.Fatal(err)
		}
		s, err := ssh.NewSignerFromKey(k)
		if err != nil {
			t.Fatal(err)
		}
		return s, k
	}
	host, _ := key()
	user, k := key()
	block, err := ssh.MarshalPrivateKey(k, "fixture")
	if err != nil {
		t.Fatal(err)
	}
	identity := write("id", pem.EncodeToMemory(block))
	ln, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	s := &server{started: make(chan string, 32), release: make(chan struct{})}
	t.Cleanup(func() { ln.Close(); close(s.release) })
	known := write("known", fmt.Appendf(nil, "[127.0.0.1]:%d %s", ln.Addr().(*net.TCPAddr).Port, ssh.MarshalAuthorizedKey(host.PublicKey())))
	s.config = write("config", fmt.Appendf(nil, `Match originalhost inspect exec "exec cat \"$HOME/blocker\""
Host prompt
 BatchMode no
 PreferredAuthentications password
Host *
 HostName 127.0.0.1
 Port %d
 IdentityFile "%s"
 UserKnownHostsFile "%s"
 GlobalKnownHostsFile /dev/null
 IdentityAgent none
 IdentitiesOnly yes
 BatchMode yes
 StrictHostKeyChecking yes
 UpdateHostKeys no
 LogLevel DEBUG3
 LogVerbose mux.c:*
 ControlMaster auto
 ControlPersist yes
 ControlPath "${HOME}/personal"
 ForwardAgent yes
 LocalForward 127.0.0.1:1 127.0.0.1:1
Host other
 User alternate
Host *
 User dev
`, ln.Addr().(*net.TCPAddr).Port, identity, known))
	cfg := &ssh.ServerConfig{
		PasswordCallback: func(ssh.ConnMetadata, []byte) (*ssh.Permissions, error) {
			return nil, errors.New("fixture rejects passwords")
		},
		PublicKeyCallback: func(meta ssh.ConnMetadata, key ssh.PublicKey) (*ssh.Permissions, error) {
			if (meta.User() == "dev" || meta.User() == "alternate") && bytes.Equal(key.Marshal(), user.PublicKey().Marshal()) {
				return nil, nil
			}
			return nil, errors.New("unexpected login")
		},
	}
	cfg.AddHostKey(host)
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			s.attempts.Add(1)
			go s.serve(c, cfg)
		}
	}()
	return s
}

func (s *server) serve(conn net.Conn, cfg *ssh.ServerConfig) {
	defer conn.Close()
	sc, chans, reqs, err := ssh.NewServerConn(conn, cfg)
	if err != nil {
		return
	}
	s.logins.Add(1)
	defer sc.Close()
	if !s.silent.Load() {
		go ssh.DiscardRequests(reqs)
	}
	for incoming := range chans {
		if incoming.ChannelType() != "session" {
			incoming.Reject(ssh.Prohibited, "session only")
			continue
		}
		if s.delayNext.Swap(false) {
			select {
			case <-time.After(3200 * time.Millisecond):
			case <-s.release:
				return
			}
		}
		ch, r, err := incoming.Accept()
		if err != nil {
			return
		}
		go s.session(ch, r, sc)
	}
}

func (s *server) session(ch ssh.Channel, r <-chan *ssh.Request, conn *ssh.ServerConn) {
	defer ch.Close()
	for req := range r {
		var payload struct{ Command string }
		if req.Type != "exec" || ssh.Unmarshal(req.Payload, &payload) != nil {
			req.Reply(false, nil)
			continue
		}
		req.Reply(true, nil)
		s.commands.Add(1)
		s.started <- payload.Command
		status := uint32(0)
		switch payload.Command {
		case "disconnect":
			io.WriteString(ch, "partial\n")
			var b [1]byte
			if _, err := io.ReadFull(ch, b[:]); err == nil {
				conn.Close()
			}
			return
		case "wait":
			io.WriteString(ch, "ready\n")
			for range r {
			}
			return
		case "wide":
			status = 256
		case "stream":
			data := bytes.Repeat([]byte("y"), 32<<10)
			for {
				if _, err := ch.Write(data); err != nil {
					return
				}
			}
		case "whoami":
			io.WriteString(ch, conn.User()+"\n")
		case "echo marker":
			io.WriteString(ch, "marker\n")
		case "split":
			ch.Write(bytes.Repeat([]byte("x"), 256<<10))
			io.WriteString(ch.Stderr(), "ready\n")
		case "delayed":
			ch.SendRequest("exit-status", false, ssh.Marshal(struct{ Status uint32 }{0}))
			io.WriteString(ch, "done\n")
			select {
			case <-r:
			case <-s.release:
			}
			return
		case "cat":
			io.Copy(ch, ch)
		case "exit 255":
			io.WriteString(ch.Stderr(), "remote error\n")
			status = 255
		case "block":
			select {
			case <-s.release:
			case <-r:
				return
			}
		case "lost":
			return
		default:
			status = 1
		}
		ch.SendRequest("exit-status", false, ssh.Marshal(struct{ Status uint32 }{status}))
		return
	}
}
