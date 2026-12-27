package integration

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

func TestInstallBuildCollision(t *testing.T) {
	home, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	dir := filepath.Join(home, "source")
	for _, name := range []string{"cmd", "internal"} {
		if err := os.CopyFS(filepath.Join(dir, name), os.DirFS("../"+name)); err != nil {
			t.Fatal(err)
		}
	}
	for _, name := range []string{"go.mod", "go.sum", "Makefile"} {
		data, err := os.ReadFile("../" + name)
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, name), data, 0600); err != nil {
			t.Fatal(err)
		}
	}
	bin := filepath.Join(dir, "build")
	if err := os.Mkdir(bin, 0700); err != nil {
		t.Fatal(err)
	}
	target := filepath.Join(bin, "agent-ssh")
	if err := os.WriteFile(target, []byte("unrelated"), 0600); err != nil {
		t.Fatal(err)
	}
	// An existing installation on PATH would mask the file conflict.
	tools := t.TempDir()
	for _, name := range []string{"go", "mktemp", "rm", "rmdir"} {
		path, err := exec.LookPath(name)
		if err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink(path, filepath.Join(tools, name)); err != nil {
			t.Fatal(err)
		}
	}
	cmd := exec.CommandContext(t.Context(), "make", "install", "VERSION=test", "BINDIR="+bin)
	cmd.Dir = dir
	cmd.Env = []string{"HOME=" + home, "PATH=" + bin + ":" + tools, "TMPDIR=" + home, "GOPROXY=off", "CGO_ENABLED=0"}
	for _, key := range []string{"GOCACHE", "GOMODCACHE"} {
		v, err := exec.Command("go", "env", key).Output()
		if err != nil {
			t.Fatal(err)
		}
		cmd.Env = append(cmd.Env, key+"="+strings.TrimSpace(string(v)))
	}
	if out, err := cmd.CombinedOutput(); err == nil || !strings.Contains(string(out), "conflicting or modified installation") {
		t.Fatalf("expected conflict: %v: %s", err, out)
	}
	if data, err := os.ReadFile(target); err != nil || string(data) != "unrelated" {
		t.Fatal("overwrote unrelated command")
	}
	if _, err := os.Stat(filepath.Join(bin, "ssh-latch")); !os.IsNotExist(err) {
		t.Fatal("wrote build into installation")
	}
}
