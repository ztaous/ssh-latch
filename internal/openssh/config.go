package openssh

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"net"
	"os/exec"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"syscall"
	"time"
)

const sshPath = "/usr/bin/ssh"

var (
	aliasPattern = regexp.MustCompile(`^[a-zA-Z0-9_][a-zA-Z0-9_.-]{0,252}$`)
	userPattern  = regexp.MustCompile(`^[a-zA-Z0-9_][a-zA-Z0-9_.$-]*$`)
)

func ValidAlias(alias string) bool { return aliasPattern.MatchString(alias) }

type Master struct {
	Destination string
	dir         string
	args        []string
}

func (m Master) Command() *exec.Cmd {
	cmd := exec.Command(sshPath, m.args...)
	cmd.Dir = m.dir
	return cmd
}

// Prepare inspects the operator's profile before applying direct-route pins.
// An explicit configuration file is used by isolated integration tests.
func Prepare(ctx context.Context, alias, path, file string, group int) (Master, error) {
	if !ValidAlias(alias) || strings.ContainsAny(path, "%$\r\n") {
		return Master{}, errors.New("invalid alias or control path")
	}
	// OpenSSH unlinks ControlPath on exit. Keep it relative to the session
	// directory so a renamed or replaced ancestor cannot redirect cleanup.
	dir, socket := filepath.Dir(path), filepath.Base(path)
	args := []string{"-M", "-N", "-T", "-S", socket}
	if file != "" {
		args = append(args, "-F", file)
	}
	for _, option := range []string{
		"ControlPersist=no", "ForkAfterAuthentication=no", "PermitLocalCommand=no",
		"ClearAllForwardings=yes", "Tunnel=no", "ForwardAgent=no", "ForwardX11=no",
		"ServerAliveInterval=15", "ServerAliveCountMax=3", "ConnectionAttempts=1",
		"LogLevel=INFO", "LogVerbose=none", "NoHostAuthenticationForLocalhost=no",
	} {
		args = append(args, "-o", option)
	}
	inspect := func(args []string) ([]byte, error) {
		query := exec.CommandContext(ctx, sshPath, append(args, "-G", alias)...)
		query.Dir = dir
		if group != 0 {
			query.SysProcAttr = &syscall.SysProcAttr{Setpgid: true, Pgid: group}
		}
		query.WaitDelay = time.Second
		return query.Output()
	}
	out, err := inspect(args)
	if err != nil {
		return Master{}, errors.New("OpenSSH configuration check failed")
	}
	cfg := make(map[string]string)
	for line := range bytes.Lines(out) {
		key, value, ok := strings.Cut(strings.TrimSuffix(string(line), "\n"), " ")
		if !ok {
			return Master{}, errors.New("malformed SSH configuration output")
		}
		switch key {
		case "userknownhostsfile", "globalknownhostsfile":
			// A relative path would change the host trust database in a
			// fresh working directory. ssh -G omits filename quoting.
			if value != "none" {
				for name := range strings.SplitSeq(value, " ") {
					if !filepath.IsAbs(name) {
						return Master{}, errors.New("known hosts paths must resolve to absolute paths without spaces")
					}
				}
			}
		case "proxyjump", "proxycommand", "remotecommand", "setenv":
			if value != "none" {
				return Master{}, fmt.Errorf("unsupported SSH setting: %s", key)
			}
		case "hostname", "user", "port", "stricthostkeychecking", "controlpath":
			if _, exists := cfg[key]; exists {
				return Master{}, fmt.Errorf("ambiguous SSH setting: %s", key)
			}
			cfg[key] = value
		}
	}
	switch cfg["stricthostkeychecking"] {
	case "ask", "accept-new", "true", "yes":
	default:
		return Master{}, errors.New("host key verification required")
	}
	host, user, port := cfg["hostname"], cfg["user"], cfg["port"]
	n, err := strconv.ParseUint(port, 10, 16)
	if err != nil || n == 0 || (!ValidAlias(host) && net.ParseIP(host) == nil) ||
		!userPattern.MatchString(user) || cfg["controlpath"] != socket {
		return Master{}, errors.New("unsupported SSH destination or control path")
	}
	args = append(args, "-o", "HostName="+host, "-l", user, "-p", port,
		"-o", "StrictHostKeyChecking="+cfg["stricthostkeychecking"])
	// Pinning a user can activate an earlier Match block. Check the complete
	// profile again before disabling proxies for the actual connection.
	pinned, err := inspect(args)
	if err != nil || !bytes.Equal(out, pinned) {
		return Master{}, errors.New("SSH configuration changed after resolving destination")
	}
	args = append(args, "-o", "ProxyCommand=none", alias)
	return Master{user + "@" + net.JoinHostPort(host, port), dir, args}, nil
}
