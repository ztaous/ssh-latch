package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"ssh-latch.local/internal/local"
)

func TestUninstallStaleSocketInLongHome(t *testing.T) {
	home, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	home = filepath.Join(home, strings.Repeat("a", 110))
	if err := os.Mkdir(home, 0700); err != nil {
		t.Fatal(err)
	}
	t.Chdir(home)
	t.Setenv("HOME", home)
	dir := filepath.Join(home, "bin")
	t.Setenv("PATH", dir)
	if err := os.WriteFile("build", []byte("#!/bin/sh\nexit 0\n"), 0700); err != nil {
		t.Fatal(err)
	}
	if err := run([]string{"install", "build"}, dir); err != nil {
		t.Fatal(err)
	}
	root, err := local.Root(false)
	if err != nil {
		t.Fatal(err)
	}
	socket := local.At(root, local.ID("fixture")).Agent
	listener, err := local.Listen(socket)
	if err != nil {
		t.Fatal(err)
	}
	listener.SetUnlinkOnClose(false)
	listener.Close()
	if err := run([]string{"uninstall"}, dir); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Lstat(filepath.Join(home, socket)); !os.IsNotExist(err) {
		t.Fatal("stale socket survived uninstall")
	}
}

func TestMaintenance(t *testing.T) {
	home, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Chdir(home)
	t.Setenv("HOME", home)
	dir := filepath.Join(home, "test bin")
	t.Setenv("PATH", dir)
	src := filepath.Join(home, "build")
	write := func(path, content string) {
		t.Helper()
		if err := os.WriteFile(path, []byte(content), 0700); err != nil {
			t.Fatal(err)
		}
	}
	check := func(args []string, success bool) {
		t.Helper()
		if err := run(args, dir); (err == nil) != success {
			t.Fatalf("%v: %v", args, err)
		}
	}
	add, del := []string{"install", src}, []string{"uninstall"}
	write(src, "#!/bin/sh\nexit 0\n")
	check(add, true)
	check(add, true)
	before, err := local.Installed(".")
	if err != nil || before == "" {
		t.Fatal(err)
	}
	write("keep", "unrelated")
	write(src, "#!/bin/sh\nexit 1\n")
	check(add, false)
	if got, err := local.Installed("."); err != nil || got != before {
		t.Fatal("failed validation changed installation")
	}
	write(src, "#!/bin/sh\n# updated\nexit 0\n")
	after, err := local.Digest(src)
	if err != nil {
		t.Fatal(err)
	}
	if err := record(before, after); err != nil {
		t.Fatal(err)
	}
	check(add, true)
	if err := record(before, after); err != nil {
		t.Fatal(err)
	}
	if got, err := local.Installed("."); err != nil || got != after {
		t.Fatal("upgrade cannot resume")
	}
	root, err := local.Root(false)
	if err != nil {
		t.Fatal(err)
	}
	live, err := local.Maintenance(root, true)
	if err != nil {
		t.Fatal(err)
	}
	check(add, false)
	check(del, false)
	live.Close()
	check(del, true)
	entries, err := os.ReadDir(dir)
	if err != nil || len(entries) != 1 || entries[0].Name() != "keep" {
		t.Fatalf("unexpected leftovers %v", entries)
	}
	write(filepath.Join(dir, helper), "unrelated")
	check(add, false)
	if err := os.Remove(filepath.Join(dir, helper)); err != nil {
		t.Fatal(err)
	}
	check(add, true)
	write(program, "modified")
	check(del, false)
	check(add, false)
	if data, err := os.ReadFile(filepath.Join(dir, program)); err != nil || string(data) != "modified" {
		t.Fatal("overwrote changes")
	}
}
