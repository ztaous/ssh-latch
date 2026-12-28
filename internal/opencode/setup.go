package opencode

import (
	"bufio"
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"

	"golang.org/x/sys/unix"

	"ssh-latch.local/internal/local"
)

var simplePath = regexp.MustCompile(`^/[a-zA-Z0-9_./-]+$`)

func Configure(alias string, remove bool) error {
	for _, file := range []*os.File{os.Stdin, os.Stdout} {
		if group, err := unix.IoctlGetInt(int(file.Fd()), unix.TIOCGPGRP); err != nil || group != unix.Getpgrp() {
			return errors.New("OpenCode configuration requires a foreground terminal")
		}
	}
	exe, err := os.Executable()
	if err != nil {
		return err
	}
	bin := filepath.Dir(exe)
	helper := filepath.Join(bin, local.Helper)
	base := os.Getenv("XDG_CONFIG_HOME")
	if base == "" {
		base = filepath.Join(os.Getenv("HOME"), ".config")
	}
	dir := filepath.Join(base, "opencode")
	if !simplePath.MatchString(dir) || !simplePath.MatchString(helper) || filepath.Clean(base) != base {
		return errors.New("expected simple absolute helper and configuration paths")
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
	for _, path := range []string{bin, dir} {
		if err := local.TrustedDirectory(path, false); err != nil {
			return err
		}
	}
	sum, err := local.Installed(bin)
	if err != nil {
		return err
	}
	if sum == "" || filepath.Base(exe) != local.Program {
		return errors.New("run setup from an installation made by make install")
	}
	if err := os.Chdir(dir); err != nil {
		return err
	}
	return configure(dir, helper, alias, sum, remove)
}

func read(name string) ([]byte, error) {
	var s unix.Stat_t
	if err := unix.Lstat(name, &s); errors.Is(err, unix.ENOENT) {
		return nil, nil
	} else if err != nil {
		return nil, err
	}
	if name == "opencode.jsonc" && s.Mode&unix.S_IFMT == unix.S_IFLNK {
		if err := unix.Stat(name, &s); err != nil {
			return nil, err
		}
		for _, private := range []string{settings, guide} {
			var target unix.Stat_t
			if unix.Stat(private, &target) == nil && target.Dev == s.Dev && target.Ino == s.Ino {
				return nil, fmt.Errorf("opencode.jsonc points to %s; keep the shared configuration separate", private)
			}
		}
	}
	if s.Mode&unix.S_IFMT != unix.S_IFREG || s.Uid != uint32(os.Geteuid()) || s.Nlink != 1 || s.Mode&0022 != 0 {
		return nil, fmt.Errorf("unsafe file: %s", name)
	}
	return os.ReadFile(name)
}

func (c integration) preview(dir string, remove bool) {
	fmt.Printf("SSH Latch for %s (all projects in this OpenCode profile)\n\n", c.alias)
	if remove {
		fmt.Println("Remove the rules and instruction reference shown below.")
		fmt.Println("Remaining OpenCode permissions will apply to agent-ssh.")
	} else {
		fmt.Printf("Allow the installed agent-ssh for %s without repeated prompts.\n", c.alias)
		fmt.Println("Block ssh-latch commands and other agent-ssh aliases.")
		fmt.Println("Keep existing restrictions on direct SSH and file transfers.")
		fmt.Println("OpenCode loads the instructions even while the latch is closed.")
		fmt.Println("Opening the latch grants shell access as the remote user.")
	}
	fmt.Printf("\nWrite %s (reformats JSON)\n", filepath.Join(dir, settings))
	if remove {
		fmt.Printf("Delete %s\n", c.guidePath)
	} else {
		fmt.Printf("Create %s and add it to OpenCode's instructions.\n", c.guidePath)
	}
	fmt.Println("Leave shared opencode.jsonc unchanged.")
	rules, _ := json.MarshalIndent(permissions(c.helper, c.alias), "", "  ")
	fmt.Printf("\nPermission rules (JSON):\n%s\n\nAgent instructions (Markdown in %s):\n%s\n", rules, guide, c.text)
}

func configure(dir, helper, alias, sum string, remove bool) error {
	before, err := read(settings)
	if err != nil {
		return err
	}
	old, err := read(guide)
	if err != nil {
		return err
	}
	shared, err := read("opencode.jsonc")
	if err != nil {
		return err
	}
	inputs := map[string][]byte{settings: before, guide: old, "opencode.jsonc": shared}
	if remove {
		if p, err := load(sharedJSON(shared)); err != nil || checkRemoved(p.permissions) != nil {
			fmt.Fprintln(os.Stderr, "Check opencode.jsonc for additional SSH Latch permissions. Teardown only removes private entries.")
		}
		shared = nil
	}
	c := integration{guidePath: filepath.Join(dir, guide), helper: helper, alias: alias}
	after, err := c.edit(before, old, shared, remove)
	if err != nil {
		return err
	}
	if after == nil {
		fmt.Println("No OpenCode changes needed.")
		return nil
	}
	c.preview(dir, remove)
	fmt.Print("Apply these changes? Type yes to confirm: ")
	answer, err := bufio.NewReader(os.Stdin).ReadString('\n')
	if err != nil || strings.TrimSpace(answer) != "yes" {
		return errors.New("cancelled")
	}
	if got, err := local.Installed(filepath.Dir(helper)); err != nil || got != sum {
		return errors.New("installation changed during confirmation; retry")
	}
	current, err := os.Stat(".")
	if err != nil {
		return err
	}
	if active, err := os.Stat(dir); err != nil || !os.SameFile(current, active) || local.TrustedDirectory(dir, false) != nil {
		return errors.New("OpenCode directory changed during confirmation; retry")
	}
	for name, want := range inputs {
		got, err := read(name)
		if err != nil || (got == nil) != (want == nil) || !bytes.Equal(got, want) {
			return fmt.Errorf("%s changed during confirmation; retry", name)
		}
	}
	if !remove {
		if err := write(guide, c.text, true); err != nil {
			return err
		}
	}
	if err := write(settings, after, before == nil); err != nil {
		if !remove {
			return errors.Join(err, removeGuide(c.text))
		}
		return err
	}
	if remove {
		if err := removeGuide(c.text); err != nil {
			return err
		}
	}
	fmt.Println("OpenCode settings updated. Verify permissions in each project before use.")
	return nil
}

func removeGuide(text []byte) error {
	if data, err := read(guide); err != nil || !bytes.Equal(data, text) {
		return errors.New("instructions changed; inspect " + guide)
	}
	return os.Remove(guide)
}

func write(name string, data []byte, create bool) error {
	f, err := os.CreateTemp(".", ".ssh-latch-")
	if err != nil {
		return err
	}
	defer os.Remove(f.Name())
	_, err = f.Write(data)
	if closeErr := f.Close(); err == nil {
		err = closeErr
	}
	if err != nil {
		return err
	}
	if create {
		return os.Link(f.Name(), name)
	}
	return os.Rename(f.Name(), name)
}
