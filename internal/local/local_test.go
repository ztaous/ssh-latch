package local

import (
	"bytes"
	"os"
	"path/filepath"
	"slices"
	"testing"
)

func TestPaths(t *testing.T) {
	home := t.TempDir()
	t.Chdir(home)
	t.Setenv("HOME", home)
	root, err := Root(true)
	if err != nil {
		t.Fatal(err)
	}
	p := At(root, ID("Test-host"))
	if p.Agent == At(root, ID("test-host")).Agent {
		t.Fatal("aliased case variants")
	}
	lock, err := p.Lock()
	if err != nil {
		t.Fatal(err)
	}
	defer lock.Close()
	if p.Closed() {
		t.Fatal("reported locked latch as closed")
	}
	if _, err := p.Lock(); err == nil {
		t.Fatal("duplicate lock")
	}
	l, err := Listen(p.Agent)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := Listen(p.Agent); err == nil {
		t.Fatal("replaced live socket")
	}
	l.SetUnlinkOnClose(false)
	l.Close()
	l, err = Listen(p.Agent)
	if err != nil {
		t.Fatal(err)
	}
	l.Close()
	if err := os.Symlink("unknown", p.Agent); err != nil {
		t.Fatal(err)
	}
	if _, err := Listen(p.Agent); err == nil {
		t.Fatal("overwrote symlink")
	}
	if err := os.Chmod(filepath.Join(root, "operator"), 0755); err != nil {
		t.Fatal(err)
	}
	if _, err := Root(false); err == nil {
		t.Fatal("accepted exposed runtime directory")
	}
}

func TestMissingAliasLock(t *testing.T) {
	home := t.TempDir()
	t.Chdir(home)
	t.Setenv("HOME", home)
	root, err := Root(true)
	if err != nil {
		t.Fatal(err)
	}
	id := ID("fixture")
	p := At(root, id)
	maintenance, err := Maintenance(root, false)
	if err != nil {
		t.Fatal(err)
	}
	defer maintenance.Close()
	for _, path := range []string{p.Agent, p.Operator, filepath.Join(p.Masters, "m1")} {
		if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, nil, 0600); err != nil {
			t.Fatal(err)
		}
		ids, err := AliasIDs(root)
		if err != nil || !slices.Equal(ids, []string{id}) || p.Closed() {
			t.Fatalf("missed %s without lock: %v, %v", path, ids, err)
		}
		if _, err := os.Lstat(p.lock); !os.IsNotExist(err) {
			t.Fatal("verification created a lock")
		}
		if err := CleanInactive(root); err == nil {
			t.Fatal("removed unverified runtime data")
		}
		if err := os.Remove(path); err != nil {
			t.Fatal(err)
		}
		if err := os.Remove(p.lock); err != nil {
			t.Fatal(err)
		}
	}
	if !p.Closed() {
		t.Fatal("empty master directory reported active")
	}
	l, err := Listen(p.Agent)
	if err != nil {
		t.Fatal(err)
	}
	l.SetUnlinkOnClose(false)
	l.Close()
	if p.Closed() {
		t.Fatal("cleared stale socket without a lock")
	}
	if err := CleanInactive(root); err != nil {
		t.Fatal(err)
	}
	for _, path := range []string{p.Agent, p.lock, p.Masters} {
		if _, err := os.Lstat(path); !os.IsNotExist(err) {
			t.Fatalf("left %s after exclusive cleanup", path)
		}
	}
}

func FuzzReceive(f *testing.F) {
	f.Add([]byte{Command, 0, 0, 0, 1, 'x'})
	f.Add([]byte{Exec, 255, 255, 255, 255})
	f.Fuzz(func(t *testing.T, b []byte) {
		if _, data, err := Receive(bytes.NewReader(b)); err == nil && len(data) > 64<<10 {
			t.Fatal("oversized frame")
		}
	})
}

func TestRecoverTemporarySocket(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Chdir(home)
	root, err := Root(true)
	if err != nil {
		t.Fatal(err)
	}
	p := At(root, ID("host"))
	lock, err := p.Lock()
	if err != nil {
		t.Fatal(err)
	}
	path, err := p.NewMaster()
	if err != nil {
		t.Fatal(err)
	}
	l, err := Listen(path + ".0123456789abcdef")
	if err != nil {
		t.Fatal(err)
	}
	l.SetUnlinkOnClose(false)
	lock.Close()
	if p.Closed() {
		t.Fatal("lost a live socket")
	}
	l.Close()
	if !p.Closed() {
		t.Fatal("failed to recover a stale socket")
	}
	maintenance, err := Maintenance(root, false)
	if err != nil {
		t.Fatal(err)
	}
	defer maintenance.Close()
	if err := CleanInactive(root); err != nil {
		t.Fatal(err)
	}
	for _, path := range []string{p.lock, p.Masters} {
		if _, err := os.Stat(path); !os.IsNotExist(err) {
			t.Fatalf("left %s", path)
		}
	}
}
