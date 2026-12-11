package guest

import (
	"bytes"
	"errors"
	"fmt"
	"os"
	"time"

	"golang.org/x/sys/unix"
)

const (
	serviceGroup     = "/system.slice/ju-jail-guest-agent.service"
	serviceGroupPath = "/sys/fs/cgroup" + serviceGroup
	workGroup        = serviceGroupPath + "/workload"
	taskLimit        = "16"
)

var errSupervisor = errors.New("guest execution supervisor failed")

func checkExecutionService() error {
	membership, err := os.ReadFile("/proc/self/cgroup")
	if err != nil {
		return fmt.Errorf("read guest service cgroup: %w", err)
	}
	if os.Geteuid() != 0 || string(membership) != "0::"+serviceGroup+"/agent\n" {
		return errors.New("guest execution requires its delegated root-owned systemd service")
	}
	if err := checkExecutionCapabilities(); err != nil {
		return err
	}
	nnp, err := unix.PrctlRetInt(unix.PR_GET_NO_NEW_PRIVS, 0, 0, 0, 0)
	if err != nil {
		return fmt.Errorf("check guest no-new-privileges state: %w", err)
	}
	if nnp != 1 {
		return errors.New("guest execution requires no-new-privileges")
	}
	if err := os.WriteFile(serviceGroupPath+"/cgroup.subtree_control", []byte("+pids"), 0); err != nil {
		return fmt.Errorf("enable guest pids controller: %w", err)
	}
	group, err := createExecutionGroup()
	if err != nil {
		return err
	}
	err = errors.Join(killExecutionGroup(), group.Close())
	return errors.Join(err, removeExecutionGroup())
}

func checkExecutionCapabilities() error {
	header := unix.CapUserHeader{Version: unix.LINUX_CAPABILITY_VERSION_3}
	var caps [2]unix.CapUserData
	if err := unix.Capget(&header, &caps[0]); err != nil {
		return fmt.Errorf("read guest execution capabilities: %w", err)
	}
	const required = 1<<unix.CAP_SETUID | 1<<unix.CAP_SETGID
	if caps[0].Effective != required || caps[0].Permitted != required ||
		caps[1].Effective != 0 || caps[1].Permitted != 0 {
		return errors.New("guest execution requires exactly CAP_SETUID and CAP_SETGID")
	}
	return nil
}

// The unit has no requested capability outside credential setup. Cgroup
// operations use the ownership of this delegated subtree. The workload
// inherits neither that ownership nor the directory descriptor.
func createExecutionGroup() (*os.File, error) {
	if err := os.Mkdir(workGroup, 0o755); err != nil { // #nosec G301 -- workload can read membership and limits; all cgroup mutation stays root-owned.
		return nil, fmt.Errorf("create guest execution cgroup: %w", err)
	}
	if err := os.WriteFile(workGroup+"/pids.max", []byte(taskLimit), 0); err != nil {
		return nil, errors.Join(fmt.Errorf("limit guest execution tasks: %w", err), removeExecutionGroup())
	}
	group, err := os.Open(workGroup)
	if err != nil {
		return nil, errors.Join(fmt.Errorf("open guest execution cgroup: %w", err), removeExecutionGroup())
	}
	return group, nil
}

func removeExecutionGroup() error {
	if err := os.Remove(workGroup); err != nil && !errors.Is(err, os.ErrNotExist) {
		return fmt.Errorf("remove guest execution cgroup: %w", err)
	}
	return nil
}

func killExecutionGroup() error {
	if err := os.WriteFile(workGroup+"/cgroup.kill", []byte("1"), 0); err != nil {
		return fmt.Errorf("kill guest execution cgroup: %w", err)
	}
	return nil
}

func waitExecutionGroup(deadline time.Time) (err error) {
	fd, err := unix.Open(workGroup+"/cgroup.events", unix.O_RDONLY|unix.O_CLOEXEC, 0)
	if err != nil {
		return err
	}
	defer func() { err = errors.Join(err, unix.Close(fd)) }()
	for {
		var data [128]byte
		n, err := unix.Pread(fd, data[:], 0)
		if err != nil {
			return err
		}
		switch {
		case bytes.HasPrefix(data[:n], []byte("populated 0\n")):
			return nil
		case !bytes.HasPrefix(data[:n], []byte("populated 1\n")):
			return errors.New("guest cgroup population state unavailable")
		}
		remaining := time.Until(deadline)
		if remaining <= 0 {
			return os.ErrDeadlineExceeded
		}
		fds := []unix.PollFd{{Fd: int32(fd), Events: unix.POLLPRI}} // #nosec G115 -- unix.Open returns a Linux C int descriptor.
		if _, err := unix.Poll(fds, int(remaining.Round(time.Millisecond)/time.Millisecond)+1); err != nil && !errors.Is(err, unix.EINTR) {
			return err
		}
	}
}
