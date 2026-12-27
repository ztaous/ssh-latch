package latch

import (
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"os"
	"os/signal"
	"path/filepath"
	"regexp"
	"syscall"
	"time"

	"ssh-latch.local/internal/local"
	"ssh-latch.local/internal/opencode"
	"ssh-latch.local/internal/openssh"
)

const usage = `Usage:
  ssh-latch open ALIAS [--duration 1h30m]
  ssh-latch status [ALIAS]
  ssh-latch close ALIAS
  ssh-latch setup opencode ALIAS
  ssh-latch teardown opencode ALIAS
  ssh-latch --help | --version

Access is shared and expires after 1h by default.
Type "extend 30m" in the opening terminal to add time. Ctrl+C revokes access.
Remote jobs can survive disconnection.`

var durationPattern = regexp.MustCompile(`^([0-9]+h)?([0-9]+m)?$`)

func Duration(s string) (time.Duration, error) {
	d, err := time.ParseDuration(s)
	if err != nil || d <= 0 || !durationPattern.MatchString(s) {
		return 0, errors.New("expected a positive duration such as 30m or 1h30m")
	}
	return d, nil
}

func Main(version, config string) int {
	args := os.Args[1:]
	if filepath.Base(os.Args[0]) == "agent-ssh" {
		if len(args) != 2 || !openssh.ValidAlias(args[0]) || len(args[1]) == 0 || len(args[1]) > openssh.MaxCommand {
			fmt.Fprintln(os.Stderr, "Usage: agent-ssh ALIAS 'REMOTE COMMAND'")
			return 2
		}
		return agent(args[0], args[1])
	}
	if len(args) == 1 {
		switch args[0] {
		case "__guard":
			return Guard()
		case "--help":
			fmt.Println(usage)
			return 0
		case "--version":
			fmt.Println("ssh-latch", version)
			return 0
		case "status":
			return management(local.Status, "")
		}
	}
	if len(args) == 3 && (args[0] == "setup" || args[0] == "teardown") && args[1] == "opencode" && openssh.ValidAlias(args[2]) {
		if err := opencode.Configure(args[2], args[0] == "teardown"); err != nil {
			fmt.Fprintln(os.Stderr, "ssh-latch:", err)
			return 1
		}
		return 0
	}
	if len(args) >= 2 && openssh.ValidAlias(args[1]) {
		switch args[0] {
		case "open":
			d := time.Hour
			if len(args) == 4 && args[2] == "--duration" {
				var err error
				d, err = Duration(args[3])
				if err != nil {
					fmt.Fprintln(os.Stderr, err)
					return 2
				}
			} else if len(args) != 2 {
				break
			}
			if err := Open(args[1], d, config); err != nil {
				fmt.Fprintln(os.Stderr, "ssh-latch:", err)
				return 1
			}
			return 0
		case "status":
			if len(args) == 2 {
				return management(local.Status, args[1])
			}
		case "close":
			if len(args) == 2 {
				return management(local.Close, args[1])
			}
		}
	}
	fmt.Fprintln(os.Stderr, usage)
	return 2
}

func management(op byte, alias string) int {
	root, complete, err := local.ManagementRoot()
	if errors.Is(err, local.ErrNoRuntime) {
		return noLatch(op, alias)
	}
	if err != nil {
		return unverified(op)
	}
	shared, err := local.Maintenance(root, true)
	if err != nil {
		return unverified(op)
	}
	defer shared.Close()
	ids := []string{local.ID(alias)}
	if alias == "" {
		if complete {
			ids, err = local.AliasIDs(root)
		} else {
			ids, err = local.OperatorIDs(root)
		}
		if err != nil {
			return unverified(op)
		}
	}
	found, failed := false, false
	for _, id := range ids {
		p := local.At(root, id)
		if complete && p.Closed() {
			continue
		}
		if requestReport(p.Operator, op, alias) {
			found = true
		} else {
			failed = true
		}
	}
	if failed || (!complete && op == local.Status) {
		return unverified(op)
	}
	if !found {
		return noLatch(op, alias)
	}
	return 0
}

func noLatch(op byte, alias string) int {
	if alias == "" {
		fmt.Println("No active latches.")
		return 0
	}
	fmt.Println(alias, "is closed")
	if op == local.Status {
		return 1
	}
	return 0
}

func requestReport(path string, op byte, alias string) bool {
	l, err := local.Dial(path)
	if err != nil {
		return false
	}
	defer l.Close()
	if l.Send(op, []byte(alias)) != nil {
		return false
	}
	k, data, err := local.Receive(l)
	if err != nil || k != local.Report {
		return false
	}
	fmt.Println(string(data))
	return true
}

func unverified(op byte) int {
	fmt.Fprintln(os.Stderr, "ssh-latch: cannot verify latch state; use Ctrl+C in the opening terminal to revoke access")
	if op == local.Status {
		return 3
	}
	return 1
}

func agent(alias, command string) int {
	reject := func(reason string) int {
		fmt.Fprintf(os.Stderr, "agent-ssh: %s: %s; command not sent\n", alias, reason)
		return 255
	}
	unknown := func() int {
		fmt.Fprintln(os.Stderr, "agent-ssh: remote outcome unknown; verify before retrying")
		return 255
	}
	l, err := local.Agent(alias)
	if err != nil {
		return reject("closed or unavailable")
	}
	defer l.Close()
	if err := l.Send(local.Exec, []byte(alias)); err != nil {
		return reject("request failed")
	}
	if err := l.Send(local.Command, []byte(command)); err != nil {
		return reject("request failed")
	}
	l.SetDeadline(time.Time{})
	signal.Ignore(syscall.SIGPIPE)
	credit := make(chan struct{}, 1)
	ready := false
	output := [2]chan []byte{make(chan []byte, 32), make(chan []byte, 32)}
	done := make(chan error, 2)
	for i, w := range []*os.File{os.Stdout, os.Stderr} {
		go func() {
			var err error
			for data := range output[i] {
				if err == nil {
					_, err = w.Write(data)
					if err != nil {
						l.Close()
					}
				}
			}
			done <- err
		}()
	}
	for {
		k, data, err := local.Receive(l)
		if err != nil {
			k = local.Unknown
		}
		switch k {
		case local.Ready:
			if ready || l.Send(local.Ready, nil) != nil {
				return unknown()
			}
			ready = true
			go forwardInput(l, credit)
		case local.InputCredit:
			select {
			case credit <- struct{}{}:
			default:
				return unknown()
			}
		case local.Stdout, local.Stderr:
			output[k-local.Stdout] <- data
		default:
			for _, ch := range output {
				close(ch)
			}
			first, second := <-done, <-done
			if k == local.Rejected {
				return reject(string(data))
			}
			if !ready {
				return reject("session setup interrupted")
			}
			if len(data) != 4 || (k != local.Exit && k != local.Incomplete) {
				return unknown()
			}
			status := binary.BigEndian.Uint32(data)
			if k == local.Exit && first == nil && second == nil {
				if status > 255 {
					fmt.Fprintf(os.Stderr, "agent-ssh: remote exit %d exceeds the local exit code range\n", status)
					return 255
				}
				return int(status)
			}
			fmt.Fprintf(os.Stderr, "agent-ssh: incomplete output; remote exit %d\n", status)
			return 255
		}
	}
}

func forwardInput(link *local.Link, credit <-chan struct{}) {
	buf := make([]byte, 32<<10)
	for {
		n, err := os.Stdin.Read(buf)
		if n > 0 {
			if link.Send(local.Stdin, buf[:n]) != nil {
				return
			}
			<-credit
		}
		if err == io.EOF {
			link.Send(local.End, nil)
			return
		}
		if err != nil {
			link.Close()
			return
		}
	}
}
