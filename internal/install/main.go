package main

import (
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"

	"ssh-latch.local/internal/local"
)

const (
	program = local.Program
	helper  = local.Helper
	receipt = local.Receipt
)

func main() {
	if err := run(os.Args[1:], os.Getenv("BINDIR")); err != nil {
		fmt.Fprintln(os.Stderr, "ssh-latch:", err)
		os.Exit(1)
	}
}

func run(args []string, dir string) error {
	remove := len(args) == 1 && args[0] == "uninstall"
	if !remove && (len(args) != 2 || args[0] != "install") {
		return errors.New("expected install FILE or uninstall")
	}
	if !filepath.IsAbs(dir) {
		return errors.New("BINDIR must be an absolute path")
	}
	dir = filepath.Clean(dir)
	var src string
	if !remove {
		var err error
		src, err = filepath.Abs(args[1])
		if err != nil {
			return err
		}
	}
	for _, name := range []string{program, helper} {
		path, err := exec.LookPath(name)
		if err != nil && !errors.Is(err, exec.ErrNotFound) {
			return err
		}
		if path != "" && filepath.Clean(path) != filepath.Join(dir, name) {
			return fmt.Errorf("PATH resolves %s elsewhere: %s", name, path)
		}
	}
	root, err := local.Root(true)
	if err != nil {
		return err
	}
	lock, err := local.Maintenance(root, false)
	if err != nil {
		return errors.New("close all latches and finish any other installation first")
	}
	defer lock.Close()
	if err := local.TrustedDirectory(dir, !remove); err != nil {
		return err
	}
	if err := os.Chdir(dir); err != nil {
		return err
	}
	old, err := local.Installed(".")
	if err != nil {
		return err
	}
	if remove {
		if old == "" {
			return errors.New("no verified installation")
		}
		bin, err := os.OpenRoot(".")
		if err != nil {
			return err
		}
		defer bin.Close()
		// Return to HOME for short, relative Unix socket addresses.
		root, err := local.Root(false)
		if err != nil {
			return err
		}
		if err := local.CleanInactive(root); err != nil {
			return err
		}
		for _, path := range []string{helper, program, receipt} {
			if err := bin.Remove(path); err != nil {
				return err
			}
		}
		return nil
	}
	if err := install(src, old); err != nil {
		return err
	}
	fmt.Println("Installed ssh-latch and agent-ssh in", dir)
	for _, name := range []string{program, helper} {
		if path, err := exec.LookPath(name); err != nil || filepath.Clean(path) != filepath.Join(dir, name) {
			fmt.Fprintln(os.Stderr, "Check PATH before using", name)
		}
	}
	return nil
}

func stage(src string) (string, error) {
	f, err := os.Open(src)
	if err != nil {
		return "", err
	}
	defer f.Close()
	tmp, err := os.CreateTemp(".", ".ssh-latch-build-")
	if err != nil {
		return "", err
	}
	_, err = io.Copy(tmp, f)
	if err == nil {
		err = tmp.Chmod(0755)
	}
	if closeErr := tmp.Close(); err == nil {
		err = closeErr
	}
	if err != nil {
		os.Remove(tmp.Name())
		return "", err
	}
	return tmp.Name(), nil
}

func record(sums ...string) error {
	tmp, err := os.CreateTemp(".", ".ssh-latch-record-")
	if err != nil {
		return err
	}
	defer os.Remove(tmp.Name())
	_, err = fmt.Fprintln(tmp, program, strings.Join(sums, " "))
	if closeErr := tmp.Close(); err == nil {
		err = closeErr
	}
	if err != nil {
		return err
	}
	return os.Rename(tmp.Name(), receipt)
}

func install(src, old string) error {
	tmp, err := stage(src)
	if err != nil {
		return err
	}
	defer os.Remove(tmp)
	sum, err := local.Digest(tmp)
	if err != nil {
		return err
	}
	if source, err := local.Digest(src); err != nil || source != sum {
		return errors.New("staged file differs from build")
	}
	if err := exec.Command(tmp, "--version").Run(); err != nil {
		return errors.New("staged executable failed validation")
	}
	if old != "" {
		// Either digest is valid across the atomic replacement. A subsequent
		// install can finish even if interrupted between the two renames.
		if err := record(old, sum); err != nil {
			return err
		}
		if err := os.Rename(tmp, program); err != nil {
			return err
		}
		return record(sum)
	}
	if err := os.Link(tmp, program); err != nil {
		return err
	}
	if err := os.Symlink(program, helper); err != nil {
		os.Remove(program)
		return err
	}
	if err := record(sum); err != nil {
		os.Remove(helper)
		os.Remove(program)
		return err
	}
	return nil
}
