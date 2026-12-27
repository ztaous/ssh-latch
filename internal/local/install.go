package local

import (
	"crypto/sha256"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"

	"golang.org/x/sys/unix"
)

const (
	Program = "ssh-latch"
	Helper  = "agent-ssh"
	Receipt = ".ssh-latch-receipt"
)

func Digest(path string) (string, error) {
	f, err := os.Open(path)
	if err != nil {
		return "", err
	}
	defer f.Close()
	h := sha256.New()
	if _, err := io.Copy(h, f); err != nil {
		return "", err
	}
	return fmt.Sprintf("%x", h.Sum(nil)), nil
}

// Installed returns the verified executable digest, or the empty string for a vacant directory.
func Installed(dir string) (string, error) {
	conflict := errors.New("conflicting or modified installation; inspect both commands and " + Receipt)
	program := filepath.Join(dir, Program)
	helper := filepath.Join(dir, Helper)
	receipt := filepath.Join(dir, Receipt)
	var s unix.Stat_t
	if err := unix.Lstat(receipt, &s); errors.Is(err, os.ErrNotExist) {
		for _, path := range []string{program, helper} {
			if _, err := os.Lstat(path); !errors.Is(err, os.ErrNotExist) {
				return "", conflict
			}
		}
		return "", nil
	}
	for name, mode := range map[string]uint32{program: 0755, receipt: 0600} {
		if unix.Lstat(name, &s) != nil || s.Mode&unix.S_IFMT != unix.S_IFREG || uint32(s.Mode)&07777 != mode ||
			s.Nlink != 1 || s.Uid != uint32(os.Geteuid()) {
			return "", conflict
		}
	}
	link, err := os.Readlink(helper)
	if err != nil || link != Program {
		return "", conflict
	}
	sum, err := Digest(program)
	if err != nil {
		return "", err
	}
	data, err := os.ReadFile(receipt)
	if err != nil {
		return "", err
	}
	fields := strings.Fields(string(data))
	if len(fields) < 2 || len(fields) > 3 || fields[0] != link ||
		(fields[1] != sum && (len(fields) != 3 || fields[2] != sum)) {
		return "", conflict
	}
	return sum, nil
}
