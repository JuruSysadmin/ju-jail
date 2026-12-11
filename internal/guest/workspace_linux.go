package guest

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path"
	"path/filepath"
	"strconv"

	"golang.org/x/sys/unix"
)

type workspaceFiles struct {
	root, staging *os.File
}

func prepareWorkspace() (workspaceFiles, error) {
	mount := filepath.Dir(WorkspaceDir)
	var mounted, parent unix.Stat_t
	var fs unix.Statfs_t
	if err := errors.Join(unix.Stat(mount, &mounted), unix.Stat(filepath.Dir(mount), &parent), unix.Statfs(mount, &fs)); err != nil {
		return workspaceFiles{}, err
	}
	if fs.Type != unix.TMPFS_MAGIC || mounted.Dev == parent.Dev || mounted.Uid != 0 ||
		mounted.Gid != workloadID || mounted.Mode&0o7777 != 0o2750 ||
		fs.Bsize <= 0 || fs.Blocks != WorkspaceBytes/uint64(fs.Bsize) || fs.Files != 4096 {
		return workspaceFiles{}, errors.New("guest file workspace requires its private setgid tmpfs")
	}
	stage := filepath.Join(mount, "staging")
	if err := os.Mkdir(stage, 0o700); err != nil {
		return workspaceFiles{}, err
	}
	if err := os.Mkdir(WorkspaceDir, 0o770); err != nil { // #nosec G301 -- private tmpfs directory is writable by the dedicated workload group.
		return workspaceFiles{}, err
	}
	// Workload credentials use the inherited group. Grant it directory
	// access regardless of the service's umask. Staging retains setgid.
	if err := os.Chmod(WorkspaceDir, 0o770); err != nil { // #nosec G302 -- same private directory, mode also permits workload traversal.
		return workspaceFiles{}, err
	}
	return openWorkspace(WorkspaceDir, stage)
}

func openWorkspace(root, stage string) (workspaceFiles, error) {
	fd, err := openWorkspacePath(unix.AT_FDCWD, root, unix.O_DIRECTORY|unix.O_PATH)
	if err != nil {
		return workspaceFiles{}, err
	}
	staging, err := openWorkspacePath(unix.AT_FDCWD, stage, unix.O_DIRECTORY|unix.O_PATH)
	if err != nil {
		return workspaceFiles{}, errors.Join(err, unix.Close(fd))
	}
	return workspaceFiles{root: os.NewFile(uintptr(fd), root), staging: os.NewFile(uintptr(staging), stage)}, nil
}

func (w workspaceFiles) close() error {
	return errors.Join(w.root.Close(), w.staging.Close())
}

func openWorkspacePath(dir int, name string, flags uint64) (int, error) {
	resolve := uint64(unix.RESOLVE_NO_SYMLINKS)
	if dir != unix.AT_FDCWD {
		resolve |= unix.RESOLVE_BENEATH | unix.RESOLVE_NO_XDEV
	}
	return unix.Openat2(dir, name, &unix.OpenHow{Flags: flags | unix.O_CLOEXEC, Resolve: resolve})
}

func (w workspaceFiles) read(ctx context.Context, name string) (_ []byte, failure error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	f, st, err := w.openFile(name, MaxFileBytes)
	if err != nil {
		return nil, err
	}
	defer func() { failure = errors.Join(failure, f.Close()) }()
	data, err := io.ReadAll(io.LimitReader(f, MaxFileBytes+1))
	if err != nil {
		return nil, err
	}
	if len(data) > MaxFileBytes {
		return nil, ErrFileLimit
	}
	if err := unix.Fstat(int(f.Fd()), &st); err != nil {
		return nil, err
	}
	if err := regularWorkspaceFile(st); err != nil {
		return nil, err
	}
	return data, ctx.Err()
}

func (w workspaceFiles) openFile(name string, limit int64) (file *os.File, st unix.Stat_t, failure error) {
	fd, err := openWorkspacePath(int(w.root.Fd()), name, unix.O_PATH|unix.O_NOFOLLOW)
	if err != nil {
		return nil, st, err
	}
	defer func() {
		if err := unix.Close(fd); err != nil {
			failure = errors.Join(failure, err)
			if file != nil {
				failure = errors.Join(failure, file.Close())
				file = nil
			}
		}
	}()

	if err := unix.Fstat(fd, &st); err != nil {
		return nil, st, err
	}
	if err := regularWorkspaceFile(st); err != nil {
		return nil, st, err
	}
	if st.Size > limit {
		return nil, st, ErrFileLimit
	}
	// O_PATH inspects the inode without opening devices or blocking on FIFOs.
	// Procfs reopens that exact descriptor with normal read permissions.
	file, err = os.Open("/proc/self/fd/" + strconv.Itoa(fd))
	return file, st, err
}

func (w workspaceFiles) write(ctx context.Context, name string, data []byte) error {
	return w.publish(ctx, name, func(f *os.File) error { return writeAll(f, data) })
}

func (w workspaceFiles) publish(ctx context.Context, name string, fill func(*os.File) error) (failure error) {
	if err := ctx.Err(); err != nil {
		return err
	}
	parent, err := openWorkspacePath(int(w.root.Fd()), path.Dir(name), unix.O_DIRECTORY|unix.O_PATH)
	if err != nil {
		return err
	}
	defer func() { failure = errors.Join(failure, unix.Close(parent)) }()

	f, err := os.CreateTemp(w.staging.Name(), "upload-")
	if err != nil {
		return err
	}
	tmp := filepath.Base(f.Name())
	stage := int(w.staging.Fd())
	committed := false
	defer func() {
		if !committed {
			failure = errors.Join(failure, unix.Unlinkat(stage, tmp, 0))
		}
	}()
	fillErr := fill(f)
	if fillErr == nil {
		// Close before rename. The workspace lives in memory.
		fillErr = f.Chmod(0o660)
	}
	if err := errors.Join(fillErr, f.Close()); err != nil {
		return err
	}

	dest := path.Base(name)
	if err := replaceableFile(parent, dest); err != nil {
		return err
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	// Rename never follows the destination leaf. A racing replacement
	// cannot redirect writes into that inode or outside the pinned parent.
	if err := unix.Renameat(stage, tmp, parent, dest); err != nil {
		return err
	}
	committed = true
	return nil
}

func replaceableFile(parent int, dest string) error {
	var st unix.Stat_t
	err := unix.Fstatat(parent, dest, &st, unix.AT_SYMLINK_NOFOLLOW)
	switch {
	case errors.Is(err, unix.ENOENT):
		return nil
	case err != nil:
		return err
	default:
		return regularWorkspaceFile(st)
	}
}

func regularWorkspaceFile(st unix.Stat_t) error {
	if st.Mode&unix.S_IFMT != unix.S_IFREG || st.Nlink != 1 {
		return ErrFileType
	}
	return nil
}

func statusForFile(err error) fileStatus {
	switch {
	case err == nil:
		return fileOK
	case errors.Is(err, context.DeadlineExceeded):
		return fileDeadline
	case errors.Is(err, context.Canceled):
		return fileCanceled
	case errors.Is(err, ErrFilePath), errors.Is(err, unix.EXDEV), errors.Is(err, unix.ELOOP), errors.Is(err, unix.ENOTDIR):
		return filePath
	case errors.Is(err, ErrFileType), errors.Is(err, unix.EISDIR):
		return fileType
	case errors.Is(err, ErrFileLimit):
		return fileLimit
	case errors.Is(err, ErrFileIntegrity):
		return fileIntegrity
	case errors.Is(err, ErrFileChanged):
		return fileChanged
	case errors.Is(err, os.ErrNotExist):
		return fileMissing
	case errors.Is(err, os.ErrPermission), errors.Is(err, unix.EROFS):
		return filePermission
	case errors.Is(err, unix.ENOSPC), errors.Is(err, unix.EDQUOT):
		return fileNoSpace
	default:
		return fileIO
	}
}

func (w workspaceFiles) run(ctx context.Context, op messageType, request *fileMessage) (fileMessage, error) {
	reply := fileMessage{}
	if request.Status != "" || (request.Data != nil) != (op == fileWrite) {
		return reply, fmt.Errorf("%w: invalid guest file request", ErrProtocol)
	}
	if err := validateFilePath(request.Path); err != nil {
		reply.Status = statusForFile(err)
		return reply, nil
	}
	if op == fileWrite {
		reply.Status = fileLimit
		if len(*request.Data) <= MaxFileBytes {
			reply.Status = statusForFile(w.write(ctx, request.Path, *request.Data))
		}
		return reply, nil
	}
	data, err := w.read(ctx, request.Path)
	reply.Status = statusForFile(err)
	if err == nil {
		reply.Data = &data
	}
	return reply, nil
}
