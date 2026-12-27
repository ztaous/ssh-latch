package integration

import (
	"os"
	"os/exec"
	"path/filepath"
	"testing"
	"time"

	"ssh-latch.local/internal/latch"
)

func TestMain(m *testing.M) {
	if config := os.Getenv("LATCH_FIXTURE_CONFIG"); config != "" {
		if len(os.Args) == 2 && os.Args[1] == "short-window" {
			if err := latch.Open("test-host", 750*time.Millisecond, config); err != nil {
				panic(err)
			}
			os.Exit(0)
		}
		os.Exit(latch.Main("fixture", config))
	}
	os.Exit(m.Run())
}

func terminalFixture(t *testing.T) (*server, *exec.Cmd) {
	t.Helper()
	s := fixture(t)
	home, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(exe, filepath.Join(home, "ssh-latch")); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("ssh-latch", filepath.Join(home, "agent-ssh")); err != nil {
		t.Fatal(err)
	}
	cmd := exec.CommandContext(t.Context(), "python3", "-B", "terminal.py")
	cmd.Env = []string{"HOME=" + home, "PATH=" + os.Getenv("PATH"), "LATCH_FIXTURE_CONFIG=" + s.config, "GORACE=atexit_sleep_ms=0"}
	return s, cmd
}

func TestOpenCode(t *testing.T) {
	if os.Getenv("SSH_LATCH_TEST_OPENCODE") != "1" {
		t.Skip("requires OpenCode V2")
	}
	s, cmd := terminalFixture(t)
	cmd.Env = append(cmd.Env, "SSH_LATCH_TEST_OPENCODE=1")
	input, err := cmd.StdinPipe()
	if err != nil {
		t.Fatal(err)
	}
	go func() {
		for {
			select {
			case command := <-s.started:
				if _, err := input.Write([]byte(command + "\n")); err != nil {
					return
				}
			case <-t.Context().Done():
				return
			}
		}
	}()
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("OpenCode: %v\n%s", err, out)
	}
	if s.attempts.Load() != 5 || s.logins.Load() != 5 || s.commands.Load() != 14 {
		t.Fatalf("attempts %d, logins %d, commands %d", s.attempts.Load(), s.logins.Load(), s.commands.Load())
	}
}

func TestTerminal(t *testing.T) {
	s, cmd := terminalFixture(t)
	if output, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("terminal: %v\n%s", err, output)
	}
	// Five password prompts are cancelled before login.
	if s.logins.Load() != 11 || s.attempts.Load() != s.logins.Load()+5 {
		t.Fatalf("unexpected connection attempts: %d, logins %d", s.attempts.Load(), s.logins.Load())
	}
	for len(s.started) > 0 {
		if cmd := <-s.started; cmd == "abandoned" || cmd == "x" {
			t.Fatal("dispatched a cancelled or incomplete request")
		}
	}
}

func TestIncompleteRuntime(t *testing.T) {
	s, cmd := terminalFixture(t)
	cmd.Env = append(cmd.Env, "SSH_LATCH_TEST_RUNTIME=1")
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("incomplete runtime: %v\n%s", err, out)
	}
	if s.attempts.Load() != 7 || s.logins.Load() != 7 || s.commands.Load() != 2 {
		t.Fatal("unexpected server activity")
	}
}

func TestInterruption(t *testing.T) {
	s, cmd := terminalFixture(t)
	cmd.Env = append(cmd.Env, "SSH_LATCH_TEST_INTERRUPTION=1")
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("interruption: %v\n%s", err, out)
	}
	if s.attempts.Load() != 9 || s.logins.Load() != 9 || s.commands.Load() != 8 {
		t.Fatalf("attempts %d, logins %d, commands %d", s.attempts.Load(), s.logins.Load(), s.commands.Load())
	}
}

func TestSilentTransport(t *testing.T) {
	if os.Getenv("SSH_LATCH_TEST_KEEPALIVE") != "1" {
		t.Skip("waits for OpenSSH keepalive timeout")
	}
	s, cmd := terminalFixture(t)
	s.silent.Store(true)
	cmd.Env = append(cmd.Env, "SSH_LATCH_TEST_KEEPALIVE=1")
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("silent transport: %v\n%s", err, out)
	}
	if s.attempts.Load() != 1 || s.logins.Load() != 1 || s.commands.Load() != 1 {
		t.Fatal("unexpected reconnect or replay")
	}
}
