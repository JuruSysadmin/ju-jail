package localapi

import (
	"errors"
	"net"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
)

func TestRecoverableResources(t *testing.T) {
	const delegated = "/sys/fs/cgroup/ju-jail.service"
	workspaceID, cgroupID, legacyID := "j"+strings.Repeat("a", 26), "j"+strings.Repeat("b", 26), "j"+strings.Repeat("c", 26)
	records := &ledger{entries: map[string]creation{
		"workspace": {ID: workspaceID, NetworkRecoveryCgroup: delegated},
		"cgroup":    {ID: cgroupID, RecoveryCgroup: delegated},
		"legacy":    {ID: legacyID},
	}}
	root, err := os.OpenRoot(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := root.Close(); err != nil {
			t.Error(err)
		}
	})
	if err := errors.Join(root.Mkdir(workspaceID, 0o700), root.Mkdir(stateDirectory, 0o700),
		root.WriteFile(".socket-generation", []byte("1"), 0o600)); err != nil {
		t.Fatal(err)
	}
	groupsDir := t.TempDir()
	if err := os.Mkdir(filepath.Join(groupsDir, cgroupID), 0o700); err != nil {
		t.Fatal(err)
	}
	groups, err := os.ReadDir(groupsDir)
	if err != nil {
		t.Fatal(err)
	}
	resources, err := recoverableResources(root, groups, records, delegated)
	if err != nil || len(resources) != 2 {
		t.Fatalf("recovery plan: resources=%v err=%v", resources, err)
	}
	checkRecoveryBindings(t, resources, workspaceID, cgroupID)
	if _, err := recoverableResources(root, groups, records, delegated+"-other"); err == nil {
		t.Fatal("planned recovery in another delegation")
	}
	if err := root.Mkdir(legacyID, 0o700); err != nil {
		t.Fatal(err)
	}
	if _, err := recoverableResources(root, groups, records, delegated); err == nil {
		t.Fatal("planned recovery for a legacy sandbox")
	}
	checkWorkspaceRemoval(t, root, workspaceID, resources[workspaceID].workspace)
}

func checkRecoveryBindings(t *testing.T, resources map[string]recoveryResource, workspaceID, cgroupID string) {
	t.Helper()
	if resource := resources[workspaceID]; resource.workspace == nil || !resource.network {
		t.Fatal("expected a networked workspace in the recovery plan")
	}
	if resource, exists := resources[cgroupID]; !exists || resource != (recoveryResource{}) {
		t.Fatal("expected an offline cgroup in the recovery plan")
	}
}

func checkWorkspaceRemoval(t *testing.T, root *os.Root, workspaceID string, identity os.FileInfo) {
	t.Helper()
	if err := errors.Join(root.Rename(workspaceID, "original"), root.Symlink("original", workspaceID)); err != nil {
		t.Fatal(err)
	}
	if err := removeRecoveredWorkspace(root, workspaceID, identity); err == nil {
		t.Fatal("removed a substituted workspace")
	}
	if err := errors.Join(root.Remove(workspaceID), root.Rename("original", workspaceID)); err != nil {
		t.Fatal(err)
	}
	if err := removeRecoveredWorkspace(root, workspaceID, identity); err != nil {
		t.Fatal(err)
	}
	if _, err := root.Lstat(workspaceID); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("workspace survived cleanup: %v", err)
	}
}

func TestRecoverStaleSupervisorSocket(t *testing.T) {
	path := filepath.Join(t.TempDir(), "api.sock")
	var config net.ListenConfig
	listener, err := config.Listen(t.Context(), "unix", path)
	if err != nil {
		t.Fatal(err)
	}
	unixListener, ok := listener.(*net.UnixListener)
	if !ok {
		t.Fatal(errors.Join(errors.New("expected Unix listener"), listener.Close()))
	}
	unixListener.SetUnlinkOnClose(false)
	if err := removeStaleSupervisorSocket(t.Context(), path); err == nil {
		t.Error("accepted a live socket")
	}
	if err := unixListener.Close(); err != nil {
		t.Fatal(err)
	}
	if err := removeStaleSupervisorSocket(t.Context(), path); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte("operator file"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := removeStaleSupervisorSocket(t.Context(), path); err == nil {
		t.Fatal("accepted a regular file in the socket path")
	}
}

func TestSupervisorSocketBindRespectsLock(t *testing.T) {
	path := filepath.Join(t.TempDir(), "api.sock")
	lock, err := lockSupervisorSocket(path + ".lock")
	if err != nil {
		t.Fatal(err)
	}
	listener, bindErr := bindSupervisorSocket(t.Context(), path)
	if err := lock.Close(); err != nil {
		t.Error(err)
	}
	if listener != nil {
		t.Fatal(errors.Join(errors.New("socket bound despite lock"), listener.Close()))
	}
	if !errors.Is(bindErr, syscall.EWOULDBLOCK) {
		t.Fatalf("expected socket bind to fail on lock contention: %v", bindErr)
	}
	listener, err = bindSupervisorSocket(t.Context(), path)
	if err != nil {
		t.Fatal(err)
	}
	if err := listener.Close(); err != nil {
		t.Fatal(err)
	}
}
