package integration

import (
	"bytes"
	"context"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"ssh-latch.local/internal/openssh"
)

func TestMaster(t *testing.T) {
	s := fixture(t)
	s.delayNext.Store(true)
	t.Chdir(t.TempDir())
	path := "c"
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	m, err := openssh.Prepare(ctx, "test-host", path, s.config, 0)
	if err != nil {
		t.Fatal(err)
	}
	cmd := m.Command()
	cmd.Env = []string{"PATH=/usr/bin:/bin", "SSH_ASKPASS_REQUIRE=never"}
	log := new(bytes.Buffer)
	cmd.Stderr = log
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	defer func() {
		if cmd.ProcessState == nil {
			cmd.Process.Kill()
			cmd.Wait()
		}
		if strings.Contains(log.String(), "marker") {
			t.Error("command leaked to diagnostics")
		}
		if t.Failed() {
			t.Log(log.String())
		}
	}()
	for {
		if _, err := os.Stat(path); err == nil {
			break
		}
		select {
		case <-ctx.Done():
			t.Fatal("master never became ready")
		case <-time.After(10 * time.Millisecond):
		}
	}
	for _, tc := range []struct {
		command string
		status  int
		output  string
	}{
		{"echo marker", 0, "marker\n"}, {"exit 255", 255, "remote error\n"}, {"other", 1, ""},
	} {
		c, err := openssh.Connect(ctx, path, cmd.Process.Pid)
		if err != nil {
			t.Fatal(err)
		}
		in, err := os.Open(os.DevNull)
		if err != nil {
			t.Fatal(err)
		}
		r, w, err := os.Pipe()
		if err != nil {
			t.Fatal(err)
		}
		r2, w2, err := os.Pipe()
		if err != nil {
			t.Fatal(err)
		}
		status, err := c.Run(tc.command, [3]*os.File{in, w, w2})
		c.Close()
		if err != nil {
			t.Fatal(err)
		}
		b, err := io.ReadAll(io.MultiReader(r, r2))
		r.Close()
		r2.Close()
		if err != nil || string(b) != tc.output || status != tc.status {
			t.Fatalf("%s: %q %d %v", tc.command, b, status, err)
		}
	}
	stale, err := openssh.Connect(ctx, path, cmd.Process.Pid)
	if err != nil {
		t.Fatal(err)
	}
	defer stale.Close()
	cmd.Process.Kill()
	cmd.Wait()
	var ends [3]*os.File
	for i := range ends {
		ends[i], err = os.OpenFile(os.DevNull, os.O_RDWR, 0)
		if err != nil {
			t.Fatal(err)
		}
	}
	if _, err := stale.Run("echo marker", ends); err == nil {
		t.Fatal("dispatched to a dead master")
	}
	if _, err := openssh.Connect(ctx, path, cmd.Process.Pid); err == nil {
		t.Fatal("reconnected")
	}
	if s.attempts.Load() != 1 || s.logins.Load() != 1 || s.commands.Load() != 3 {
		t.Fatal("unexpected server activity")
	}
}

func TestChangedHostKey(t *testing.T) {
	s := fixture(t)
	other := fixture(t)
	t.Chdir(t.TempDir())
	known := filepath.Join(filepath.Dir(s.config), "known")
	read := func(path string) []byte {
		b, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		return b
	}
	name, _, _ := bytes.Cut(read(known), []byte(" "))
	_, key, _ := bytes.Cut(read(filepath.Join(filepath.Dir(other.config), "known")), []byte(" "))
	if err := os.WriteFile(known, append(append(name, ' '), key...), 0600); err != nil {
		t.Fatal(err)
	}
	m, err := openssh.Prepare(t.Context(), "test-host", "c", s.config, 0)
	if err != nil {
		t.Fatal(err)
	}
	cmd := m.Command()
	cmd.Env = []string{"PATH=/usr/bin:/bin", "SSH_ASKPASS_REQUIRE=never", "LC_ALL=C"}
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	timer := time.AfterFunc(5*time.Second, func() { cmd.Process.Kill() })
	err = cmd.Wait()
	if !timer.Stop() || err == nil || s.logins.Load() != 0 || s.attempts.Load() != 1 {
		t.Fatal("changed key was not rejected before login")
	}
}
