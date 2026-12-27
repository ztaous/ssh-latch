package local

import (
	"crypto/sha256"
	"errors"
	"fmt"
	"maps"
	"net"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"

	"golang.org/x/sys/unix"
)

type Paths struct {
	Agent, Operator, Masters string
	lock                     string
}

var ErrNoRuntime = errors.New("no latch runtime directory")

// TrustedDirectory checks the full path to a user-owned installation or configuration directory.
func TrustedDirectory(dir string, create bool) error {
	if !filepath.IsAbs(dir) || dir == "/" || filepath.Clean(dir) != dir {
		return errors.New("choose an absolute user-owned directory")
	}
	path := "/"
	for _, part := range strings.Split(strings.TrimPrefix(dir, "/"), "/") {
		path = filepath.Join(path, part)
		if create {
			if err := os.Mkdir(path, 0755); err != nil && !errors.Is(err, os.ErrExist) {
				return err
			}
		}
		var s unix.Stat_t
		if err := unix.Lstat(path, &s); err != nil {
			return err
		}
		if s.Mode&unix.S_IFMT != unix.S_IFDIR || (s.Uid != uint32(os.Geteuid()) && (path == dir || s.Uid != 0)) ||
			(s.Mode&0022 != 0 && (path == dir || s.Mode&unix.S_ISVTX == 0)) {
			return fmt.Errorf("unsafe directory: %s", path)
		}
	}
	return nil
}

func ID(alias string) string {
	return fmt.Sprintf("%x", sha256.Sum256([]byte(alias)))[:24]
}

func At(root, id string) Paths {
	return Paths{
		filepath.Join(root, "agent", id),
		filepath.Join(root, "operator", id),
		filepath.Join(root, "master", id),
		filepath.Join(root, id+".lock"),
	}
}

func Root(create bool) (string, error) {
	return runtimeRoot(create, "agent", "operator", "master")
}

// ManagementRoot verifies the operator endpoint's parent independently.
// If session directories are damaged, only a live broker can confirm closure.
func ManagementRoot() (root string, complete bool, err error) {
	root, err = runtimeRoot(false, "operator")
	if err != nil {
		return "", false, err
	}
	complete = private(filepath.Join(root, "agent"), false) == nil &&
		private(filepath.Join(root, "master"), false) == nil
	return root, complete, nil
}

func Agent(alias string) (*Link, error) {
	root, err := runtimeRoot(false, "agent")
	if err != nil {
		return nil, err
	}
	return Dial(At(root, ID(alias)).Agent)
}

func runtimeRoot(create bool, dirs ...string) (string, error) {
	home, err := os.UserHomeDir()
	if err != nil || !filepath.IsAbs(home) || strings.ContainsAny(home, "%$\r\n") {
		return "", errors.New("invalid home directory")
	}
	// Keep socket names within sockaddr_un on both systems. The CLI changes
	// directory once, before starting workers or evaluating SSH configuration.
	if err := os.Chdir(home); err != nil {
		return "", err
	}
	var parent unix.Stat_t
	if unix.Stat(".", &parent) != nil || parent.Uid != uint32(os.Geteuid()) || parent.Mode&0022 != 0 {
		return "", errors.New("unsafe home directory")
	}
	for _, dir := range []string{".local", ".local/run"} {
		if create {
			if err := os.Mkdir(dir, 0700); err != nil && !errors.Is(err, os.ErrExist) {
				return "", err
			}
		}
		var stat unix.Stat_t
		if err := unix.Lstat(dir, &stat); err != nil {
			if !create && errors.Is(err, os.ErrNotExist) {
				return "", ErrNoRuntime
			}
			return "", err
		}
		if stat.Mode&unix.S_IFMT != unix.S_IFDIR || stat.Uid != uint32(os.Geteuid()) || stat.Mode&0022 != 0 {
			return "", errors.New("unsafe runtime parent")
		}
	}
	root := filepath.Join(".local", "run", "ssh-latch")
	if err := private(root, create); err != nil {
		if !create && errors.Is(err, os.ErrNotExist) {
			return "", ErrNoRuntime
		}
		return "", err
	}
	for _, dir := range dirs {
		if err := private(filepath.Join(root, dir), create); err != nil {
			return "", err
		}
	}
	return root, nil
}

func private(path string, create bool) error {
	if create {
		if err := os.MkdirAll(path, 0700); err != nil {
			return err
		}
	}
	var stat unix.Stat_t
	if err := unix.Lstat(path, &stat); err != nil {
		return err
	}
	if stat.Mode&unix.S_IFMT != unix.S_IFDIR || stat.Uid != uint32(os.Geteuid()) || stat.Mode&0777 != 0700 {
		return errors.New("unsafe runtime directory")
	}
	return nil
}

func lock(path string, mode, flags int) (*os.File, error) {
	fd, err := unix.Open(path, unix.O_RDWR|unix.O_NOFOLLOW|unix.O_CLOEXEC|unix.O_NONBLOCK|flags, 0600)
	if err != nil {
		return nil, err
	}
	f := os.NewFile(uintptr(fd), path)
	var stat unix.Stat_t
	if unix.Fstat(fd, &stat) != nil || stat.Uid != uint32(os.Geteuid()) || stat.Mode&unix.S_IFMT != unix.S_IFREG || stat.Mode&0077 != 0 || stat.Nlink != 1 {
		f.Close()
		return nil, errors.New("unsafe lock file")
	}
	if err := unix.Flock(fd, mode|unix.LOCK_NB); err != nil {
		f.Close()
		return nil, err
	}
	return f, nil
}

func Maintenance(root string, shared bool) (*os.File, error) {
	mode := unix.LOCK_EX
	if shared {
		mode = unix.LOCK_SH
	}
	return lock(filepath.Join(root, "install.lock"), mode, unix.O_CREAT)
}

func (p Paths) Lock() (*os.File, error) { return lock(p.lock, unix.LOCK_EX, unix.O_CREAT) }

func (p Paths) Closed() bool {
	f, err := lock(p.lock, unix.LOCK_EX, 0)
	if errors.Is(err, os.ErrNotExist) {
		// A running broker can still hold an unlinked lock. Do not replace
		// it or remove any remaining sockets during a management request.
		for _, path := range []string{p.Agent, p.Operator} {
			if _, err := os.Lstat(path); !errors.Is(err, os.ErrNotExist) {
				return false
			}
		}
		if err := private(p.Masters, false); err != nil {
			return errors.Is(err, os.ErrNotExist)
		}
		entries, err := os.ReadDir(p.Masters)
		return err == nil && len(entries) == 0
	}
	if err != nil {
		return false
	}
	defer f.Close()
	return p.recover() == nil
}

var aliasID = regexp.MustCompile(`^[0-9a-f]{24}$`)

// AliasIDs includes sockets and master directories even if a lock disappeared.
func AliasIDs(root string) ([]string, error) {
	return aliasIDs(root, "", "agent", "operator", "master")
}

func OperatorIDs(root string) ([]string, error) {
	return aliasIDs(root, "operator")
}

func aliasIDs(root string, dirs ...string) ([]string, error) {
	ids := make(map[string]struct{})
	for _, dir := range dirs {
		entries, err := os.ReadDir(filepath.Join(root, dir))
		if err != nil {
			return nil, err
		}
		for _, entry := range entries {
			id := entry.Name()
			if dir == "" {
				var ok bool
				if id, ok = strings.CutSuffix(id, ".lock"); !ok {
					continue
				}
			}
			if aliasID.MatchString(id) {
				ids[id] = struct{}{}
			}
		}
	}
	return slices.Sorted(maps.Keys(ids)), nil
}

// CleanInactive requires the exclusive maintenance lock. Keep its inode
// and the shared directory structure stable for concurrent invocations.
func CleanInactive(root string) error {
	ids, err := AliasIDs(root)
	if err != nil {
		return err
	}
	for _, id := range ids {
		p := At(root, id)
		// Exclusive maintenance excludes all brokers, so we can replace
		// a lost lock and verify stale sockets before removing them.
		f, err := p.Lock()
		if err != nil {
			return err
		}
		err = p.recover()
		f.Close()
		if err != nil {
			return errors.New("cannot verify inactive runtime resources")
		}
		if err := os.Remove(p.Masters); err != nil && !errors.Is(err, os.ErrNotExist) {
			return err
		}
		if info, err := os.Lstat(p.lock); err != nil || info.Size() != 0 {
			return errors.New("unexpected alias lock")
		}
		if err := os.Remove(p.lock); err != nil {
			return err
		}
	}
	return nil
}

func socket(path string) error {
	var stat unix.Stat_t
	if err := unix.Lstat(path, &stat); err != nil {
		return err
	}
	if stat.Mode&unix.S_IFMT != unix.S_IFSOCK || stat.Uid != uint32(os.Geteuid()) || stat.Mode&0077 != 0 {
		return errors.New("unsafe local socket")
	}
	return nil
}

func SameUser(c *net.UnixConn) bool {
	raw, err := c.SyscallConn()
	if err != nil {
		return false
	}
	ok := false
	err = raw.Control(func(fd uintptr) { ok = sameUID(int(fd)) })
	return err == nil && ok
}

func stale(path string) error {
	if err := socket(path); err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil
		}
		return err
	}
	c, err := net.DialTimeout("unix", path, Handshake)
	if err == nil {
		c.Close()
		return errors.New("live socket exists")
	}
	if !errors.Is(err, unix.ECONNREFUSED) {
		return errors.New("cannot verify stale socket")
	}
	return os.Remove(path)
}

var (
	masterDirectory = regexp.MustCompile(`^m[0-9]+$`)
	masterSocket    = regexp.MustCompile(`^c(\.[a-zA-Z0-9]{16})?$`)
)

// recover runs under the alias lock, including after an unclean broker exit.
func (p Paths) recover() error {
	for _, path := range []string{p.Agent, p.Operator} {
		if err := stale(path); err != nil {
			return err
		}
	}
	if err := private(p.Masters, false); err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil
		}
		return err
	}
	entries, err := os.ReadDir(p.Masters)
	if err != nil {
		return err
	}
	for _, e := range entries {
		dir := filepath.Join(p.Masters, e.Name())
		if !masterDirectory.MatchString(e.Name()) || private(dir, false) != nil {
			return errors.New("unexpected master directory")
		}
		sockets, err := os.ReadDir(dir)
		if err != nil {
			return err
		}
		for _, entry := range sockets {
			if !masterSocket.MatchString(entry.Name()) {
				return errors.New("unexpected master file")
			}
			if err := stale(filepath.Join(dir, entry.Name())); err != nil {
				return err
			}
		}
		if err := os.Remove(dir); err != nil {
			return err
		}
	}
	return nil
}

func (p Paths) NewMaster() (string, error) {
	if err := p.recover(); err != nil {
		return "", err
	}
	if err := private(p.Masters, true); err != nil {
		return "", err
	}
	dir, err := os.MkdirTemp(p.Masters, "m")
	if err != nil {
		return "", err
	}
	path := filepath.Join(dir, "c")
	// OpenSSH binds a temporary name with a 17-byte suffix first.
	if len(path)+17 >= len(unix.RawSockaddrUnix{}.Path) {
		os.Remove(dir)
		return "", errors.New("runtime path too long for OpenSSH control socket")
	}
	return path, nil
}

func Listen(path string) (*net.UnixListener, error) {
	if err := private(filepath.Dir(path), false); err != nil {
		return nil, err
	}
	if err := stale(path); err != nil {
		return nil, err
	}
	l, err := net.ListenUnix("unix", &net.UnixAddr{Name: path, Net: "unix"})
	if err != nil {
		return nil, err
	}
	if err := os.Chmod(path, 0600); err != nil {
		l.Close()
		return nil, err
	}
	return l, nil
}
