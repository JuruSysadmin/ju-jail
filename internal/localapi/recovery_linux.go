package localapi

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"maps"
	"net"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"time"

	"golang.org/x/sys/unix"

	"runner/internal/guestnet"
	"runner/internal/jailer"
)

// reconcile is called with both startup locks held, before any VM can start.
func (cfg SupervisorConfig) reconcile(ctx context.Context, cgroup *os.File, records *ledger, logger *slog.Logger) (failure error) {
	procs, err := os.ReadFile(filepath.Join(cfg.Cgroup, workerCgroup, "cgroup.procs")) // #nosec G304 -- operator-supplied dedicated cgroup path.
	if err != nil {
		return err
	}
	if !slices.Contains(strings.Fields(string(procs)), strconv.Itoa(os.Getpid())) {
		return errors.New("supervisor must belong to the delegated runner subgroup")
	}
	workspace, err := os.OpenRoot(cfg.Workspace)
	if err != nil {
		return err
	}
	defer func() { failure = errors.Join(failure, workspace.Close()) }()
	groups, err := cgroup.ReadDir(-1)
	if err != nil {
		return err
	}
	resources, err := recoverableResources(workspace, groups, records, cfg.Cgroup)
	if err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	for _, id := range slices.Sorted(maps.Keys(resources)) {
		if err := ctx.Err(); err != nil {
			return err
		}
		if err := jailer.RecoverCgroup(ctx, cfg.Cgroup, id); err != nil {
			return fmt.Errorf("recover sandbox %q cgroup: %w", id, err)
		}
		if resource := resources[id]; resource.workspace != nil {
			if err := recoverWorkspace(ctx, workspace, id, resource); err != nil {
				return fmt.Errorf("recover sandbox %q workspace: %w", id, err)
			}
		}
		logger.InfoContext(ctx, "recovered sandbox resources", "sandbox_id", id)
	}
	return nil
}

func recoverWorkspace(ctx context.Context, workspace *os.Root, id string, resource recoveryResource) error {
	if resource.network {
		if err := recoverWorkspaceNetwork(ctx, workspace, id, resource.workspace); err != nil {
			return fmt.Errorf("recover guest network: %w", err)
		}
	}
	return removeRecoveredWorkspace(workspace, id, resource.workspace)
}

func recoverWorkspaceNetwork(ctx context.Context, workspace *os.Root, id string, expected os.FileInfo) error {
	root, err := workspace.OpenRoot(id)
	if err != nil {
		return err
	}
	actual, err := root.Stat(".")
	if err != nil {
		return errors.Join(err, root.Close())
	}
	if !os.SameFile(actual, expected) {
		return errors.Join(errors.New("sandbox workspace identity changed"), root.Close())
	}
	return errors.Join(guestnet.Recover(ctx, root), root.Close())
}

type recoveryResource struct {
	workspace os.FileInfo
	network   bool
}

func recoverableResources(workspace *os.Root, groups []os.DirEntry, records *ledger, delegated string) (map[string]recoveryResource, error) {
	files, err := fs.ReadDir(workspace.FS(), ".")
	if err != nil {
		return nil, err
	}
	owned := make(map[string]bool)
	for _, record := range records.entries {
		switch delegated {
		case record.RecoveryCgroup:
			owned[record.ID] = false
		case record.NetworkRecoveryCgroup:
			owned[record.ID] = true
		}
	}
	resources, err := recoverableWorkspaces(files, owned)
	if err != nil {
		return nil, err
	}
	for _, group := range groups {
		name := group.Name()
		if !group.IsDir() || name == workerCgroup {
			continue
		}
		network, ok := owned[name]
		if !ok {
			return nil, fmt.Errorf("cgroup %q requires manual reconciliation", name)
		}
		if _, exists := resources[name]; exists {
			continue
		}
		if network {
			return nil, fmt.Errorf("network sandbox %q is missing its workspace and requires manual reconciliation", name)
		}
		resources[name] = recoveryResource{}
	}
	return resources, nil
}

func recoverableWorkspaces(files []os.DirEntry, owned map[string]bool) (map[string]recoveryResource, error) {
	resources := make(map[string]recoveryResource)
	for _, file := range files {
		name := file.Name()
		if name == stateDirectory && file.IsDir() || name == ".socket-generation" && file.Type().IsRegular() {
			continue
		}
		network, ok := owned[name]
		if !ok {
			return nil, fmt.Errorf("workspace entry %q requires manual reconciliation", name)
		}
		info, err := privateWorkspaceEntry(file)
		if err != nil {
			return nil, fmt.Errorf("workspace entry %q: %w", name, err)
		}
		resources[name] = recoveryResource{workspace: info, network: network}
	}
	return resources, nil
}

func privateWorkspaceEntry(entry os.DirEntry) (os.FileInfo, error) {
	info, err := entry.Info()
	if err != nil {
		return nil, err
	}
	stat, ok := info.Sys().(*syscall.Stat_t)
	if !ok || int(stat.Uid) != os.Geteuid() || !info.IsDir() || info.Mode().Perm()&0o077 != 0 {
		return nil, errors.New("expected a private supervisor-owned sandbox workspace")
	}
	return info, nil
}

func removeRecoveredWorkspace(root *os.Root, id string, expected os.FileInfo) error {
	actual, err := root.Lstat(id)
	if err != nil {
		return err
	}
	if !actual.IsDir() || !os.SameFile(actual, expected) {
		return errors.New("sandbox workspace identity changed")
	}
	return root.RemoveAll(id)
}

func bindSupervisorSocket(ctx context.Context, path string) (net.Listener, error) {
	// Distinct pools can be configured with the same socket. Serialize the
	// stale probe and bind-to-listen interval across those pools.
	lock, err := lockSupervisorSocket(path + ".lock")
	if err != nil {
		return nil, fmt.Errorf("lock supervisor socket: %w", err)
	}
	if err := removeStaleSupervisorSocket(ctx, path); err != nil {
		return nil, errors.Join(fmt.Errorf("recover supervisor socket: %w", err), lock.Close())
	}
	var config net.ListenConfig
	listener, err := config.Listen(ctx, "unix", path)
	if err := errors.Join(err, lock.Close()); err != nil {
		if listener != nil {
			err = errors.Join(err, listener.Close())
		}
		return nil, err
	}
	return listener, nil
}

func lockSupervisorSocket(path string) (*os.File, error) {
	// The caller has verified the root-owned socket parent. Keep this file
	// across startups so contenders always lock the same inode.
	fd, err := unix.Open(path, unix.O_CREAT|unix.O_NOFOLLOW|unix.O_NONBLOCK|unix.O_RDWR|unix.O_CLOEXEC, 0o600)
	if err != nil {
		return nil, err
	}
	file := os.NewFile(uintptr(fd), path)
	var stat unix.Stat_t
	if err := unix.Fstat(fd, &stat); err != nil {
		return nil, errors.Join(err, file.Close())
	}
	if stat.Mode != unix.S_IFREG|0o600 || int(stat.Uid) != os.Geteuid() || stat.Nlink != 1 {
		return nil, errors.Join(errors.New("expected a private supervisor socket lock"), file.Close())
	}
	if err := unix.Flock(fd, unix.LOCK_EX|unix.LOCK_NB); err != nil {
		return nil, errors.Join(err, file.Close())
	}
	return file, nil
}

func removeStaleSupervisorSocket(ctx context.Context, path string) error {
	info, err := os.Lstat(path)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	stat, ok := info.Sys().(*syscall.Stat_t)
	if !ok || int(stat.Uid) != os.Geteuid() || info.Mode()&os.ModeSocket == 0 {
		return errors.New("supervisor socket path is occupied by an unexpected entry")
	}
	dialer := net.Dialer{Timeout: time.Second}
	conn, err := dialer.DialContext(ctx, "unix", path)
	if err == nil {
		return errors.Join(errors.New("supervisor socket is already serving"), conn.Close())
	}
	if !errors.Is(err, syscall.ECONNREFUSED) {
		return fmt.Errorf("probe existing supervisor socket: %w", err)
	}
	current, err := os.Lstat(path)
	if err != nil {
		return err
	}
	if !os.SameFile(current, info) {
		return errors.New("supervisor socket identity changed")
	}
	return os.Remove(path)
}
