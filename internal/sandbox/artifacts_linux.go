package sandbox

import (
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"

	"golang.org/x/sys/unix"
)

const kernelName, diskName = "vmlinux", "rootfs.ext4"

func checkWorkspaceMount(path string) error {
	var fs unix.Statfs_t
	if err := unix.Statfs(path, &fs); err != nil {
		return fmt.Errorf("inspect sandbox workspace mount: %w", err)
	}
	if fs.Flags&(unix.ST_NODEV|unix.ST_NOEXEC) != 0 {
		return errors.New("sandbox workspace requires a mount that permits devices and executable files")
	}
	return nil
}

// The guest never sees the source paths. The hash is computed on the exact
// bytes written into the exclusive jailer workspace.
func (s Spec) prepare(ctx context.Context, root *os.Root) error {
	if err := copyArtifact(ctx, root, s.Kernel, kernelName, s.Profile.kernel, 0o444); err != nil {
		return err
	}
	if err := copyArtifact(ctx, root, s.RootFS, diskName, s.Profile.rootFS, 0o600); err != nil {
		return err
	}
	// Kernel remains read only. Only the private disk copy belongs to the VMM.
	return root.Chown(diskName, int(s.UID), int(s.GID))
}

func copyArtifact(ctx context.Context, root *os.Root, src, name string, want digest, mode os.FileMode) error {
	out, err := root.OpenFile(name, os.O_WRONLY|os.O_CREATE|os.O_EXCL, mode)
	if err != nil {
		return fmt.Errorf("create %s: %w", name, err)
	}
	return errors.Join(checkArtifact(ctx, src, out, want), out.Close())
}

func checkArtifact(ctx context.Context, path string, dst io.Writer, want digest) (err error) {
	resolved, err := filepath.EvalSymlinks(path)
	if err != nil {
		return err
	}
	if resolved != path {
		return fmt.Errorf("artifact requires a canonical path: %q", path)
	}
	// O_NONBLOCK avoids waiting on a substituted FIFO. Fstat below admits
	// only a regular file, and O_NOFOLLOW rejects a final symlink.
	fd, err := unix.Open(path, unix.O_RDONLY|unix.O_NOFOLLOW|unix.O_NONBLOCK|unix.O_CLOEXEC, 0)
	if err != nil {
		return fmt.Errorf("open artifact %q: %w", path, err)
	}
	file := os.NewFile(uintptr(fd), path)
	defer func() { err = errors.Join(err, file.Close()) }()
	info, err := file.Stat()
	if err != nil {
		return err
	}
	if !info.Mode().IsRegular() || (want.Size > 0 && info.Size() != want.Size) {
		return fmt.Errorf("unexpected artifact type or size: %q", path)
	}
	hash := sha256.New()
	reader := readFunc(func(p []byte) (int, error) {
		if err := ctx.Err(); err != nil {
			return 0, err
		}
		return file.Read(p)
	})
	n, err := io.Copy(io.MultiWriter(dst, hash), io.LimitReader(reader, info.Size()+1))
	if err != nil {
		return fmt.Errorf("read artifact %q: %w", path, err)
	}
	if n != info.Size() || !strings.EqualFold(fmt.Sprintf("%x", hash.Sum(nil)), want.SHA256) {
		return fmt.Errorf("SHA-256 mismatch: %q", path)
	}
	return nil
}

type readFunc func([]byte) (int, error)

func (read readFunc) Read(p []byte) (int, error) { return read(p) }
