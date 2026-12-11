package jailer

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"

	"golang.org/x/sys/unix"
)

func (c Config) args() []string {
	args := []string{
		"--id", c.ID,
		"--exec-file", c.FirecrackerPath,
		"--uid", strconv.FormatUint(uint64(c.UID), 10),
		"--gid", strconv.FormatUint(uint64(c.GID), 10),
		"--chroot-base-dir", filepath.Join(c.BaseDir, c.ID),
		"--cgroup-version", "2",
	}
	if c.Resources.root != "" {
		parent := strings.TrimPrefix(c.Resources.root, unifiedMount+"/")
		args = append(args, "--parent-cgroup", filepath.Join(parent, c.ID))
	}
	if c.netNSPath != "" {
		args = append(args, "--netns", c.netNSPath)
	}
	return append(args, "--", "--api-sock", "/"+c.apiSocketName())
}

func (c Config) validate() error {
	if err := ValidateIdentity(c.ID, c.UID, c.GID); err != nil {
		return err
	}
	if c.StartupTimeout <= 0 || c.ShutdownTimeout <= 0 {
		return errors.New("invalid jailer timeout")
	}
	if err := c.Resources.validate(); err != nil {
		return err
	}
	return c.validatePaths()
}

func (c Config) validatePaths() error {
	for _, path := range []string{c.BaseDir, c.FirecrackerPath, c.JailerPath} {
		if err := canonicalTrustedPath(path); err != nil {
			return err
		}
	}
	for _, path := range []string{c.JailerPath, c.FirecrackerPath} {
		info, err := os.Stat(path)
		if err != nil {
			return err
		}
		if !info.Mode().IsRegular() || info.Mode().Perm()&0o111 == 0 {
			return fmt.Errorf("invalid executable %q", path)
		}
	}
	var stat unix.Stat_t
	if err := unix.Stat(c.BaseDir, &stat); err != nil {
		return err
	}
	if stat.Mode&unix.S_IFMT != unix.S_IFDIR || stat.Mode&0o077 != 0 || int64(stat.Uid) != int64(os.Geteuid()) {
		return errors.New("base directory must be private and owned by supervisor")
	}
	if len(c.SocketPath()) >= len(unix.RawSockaddrUnix{}.Path) {
		return errors.New("API socket path too long")
	}
	return nil
}

func canonicalTrustedPath(path string) error {
	if !filepath.IsAbs(path) || path != filepath.Clean(path) {
		return fmt.Errorf("requires canonical absolute path: %q", path)
	}
	resolved, err := filepath.EvalSymlinks(path)
	if err != nil {
		return err
	}
	if err := trustedPath(resolved); err != nil {
		return err
	}
	if resolved != path {
		return fmt.Errorf("symlink in configured path %q", path)
	}
	return nil
}

// Jailer opens its arguments by name. Require that only the operator or
// root can replace components, including when the private base is under /tmp.
func trustedPath(path string) error {
	for {
		var stat unix.Stat_t
		if err := unix.Lstat(path, &stat); err != nil {
			return fmt.Errorf("inspect %s: %w", path, err)
		}
		trustedOwner := stat.Uid == 0 || int64(stat.Uid) == int64(os.Geteuid())
		stickyDirectory := stat.Mode&unix.S_IFMT == unix.S_IFDIR && stat.Mode&unix.S_ISVTX != 0
		if !trustedOwner || (stat.Mode&0o022 != 0 && !stickyDirectory) {
			return fmt.Errorf("untrusted ownership or write permissions: %s", path)
		}
		if path == "/" {
			return nil
		}
		path = filepath.Dir(path)
	}
}

type workspace struct {
	base *os.Root
	id   string
	info os.FileInfo
}

func reserve(c Config) (workspace, error) {
	base, err := os.OpenRoot(c.BaseDir)
	if err != nil {
		return workspace{}, err
	}
	if err := base.Mkdir(c.ID, 0o700); err != nil {
		return workspace{}, errors.Join(err, base.Close())
	}
	info, err := base.Lstat(c.ID)
	if err != nil {
		// Keep ownership if a created path could not be identified. Cleanup
		// can confirm absence later, but must not delete an unknown entry.
		return workspace{base: base, id: c.ID}, err
	}
	return workspace{base: base, id: c.ID, info: info}, nil
}

func (w workspace) cleanup() error {
	info, err := w.base.Lstat(w.id)
	switch {
	case errors.Is(err, syscall.ENOENT):
		return nil
	case err != nil:
		return err
	case w.info == nil || !os.SameFile(info, w.info):
		return errors.New("workspace identity changed; refusing cleanup")
	default:
		return w.base.RemoveAll(w.id)
	}
}

// release closes the root only after cleanup succeeds. A failed Close has an
// uncertain descriptor state, so it is recorded without reusing that descriptor.
func (w workspace) release() func() error {
	var removed bool
	var closeErr error
	return func() error {
		if !removed {
			if err := w.cleanup(); err != nil {
				return err
			}
			removed = true
			closeErr = w.base.Close()
		}
		return closeErr
	}
}
