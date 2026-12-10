//go:build integration && unix

// Integration tests against the installed Firecracker v1.17.0 binary.
//
// Requirements: a `firecracker` binary reporting v1.17.0 in PATH. The tests
// run the VMM directly (no jailer, no guest boot, no privileges) on a
// private Unix socket and temporary workspace, and kill+wait the process on
// every path. They are opt-in (`make integration`) and never run in the unit
// suite or CI.
//
// What is validated against the real VMM:
//   - success (2xx): GET /version, GET /, PUT /machine-config, and
//     PUT /boot-source / PUT /drives/{id} pointing at existing files;
//   - error paths only (400 + fault_message): invalid machine config,
//     missing kernel/rootfs files, and InstanceStart / Pause / Resume /
//     SendCtrlAltDel before a successful start. A full boot cycle is NOT
//     covered here; it needs a real kernel/rootfs and the jailer flow.
package firecracker

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/google/go-cmp/cmp"
)

const integrationInstanceID = "integration-probe"

// launchFirecracker starts Firecracker on a private socket inside a
// temporary workspace and polls GetVersion until it answers. Ownership: the
// serving goroutine owns cmd.Wait; t.Cleanup kills the process, drains the
// wait, closes idle client connections, and removes the workspace.
func launchFirecracker(t *testing.T) (*Client, string) {
	t.Helper()
	bin, err := exec.LookPath("firecracker")
	if err != nil {
		t.Skipf("firecracker binary not found in PATH: %v", err)
	}
	dir, err := os.MkdirTemp("/tmp", "jj-fc-int-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := os.RemoveAll(dir); err != nil {
			t.Error(err)
		}
	})

	logPath := filepath.Join(dir, "firecracker.log")
	// #nosec G304 -- path is inside this test's own MkdirTemp workspace.
	logFile, err := os.Create(logPath)
	if err != nil {
		t.Fatal(err)
	}
	sock := filepath.Join(dir, "api.sock")
	// #nosec G204 -- test-only launch of the binary resolved from PATH with
	// constant flags and this test's own temporary socket path.
	cmd := exec.CommandContext(t.Context(), bin, "--api-sock", sock, "--id", integrationInstanceID)
	cmd.Stdout = logFile
	cmd.Stderr = logFile
	if err := cmd.Start(); err != nil {
		t.Fatalf("start firecracker: %v", err)
	}
	exited := make(chan struct{})
	var waitErr error
	go func() {
		waitErr = cmd.Wait()
		close(exited)
	}()
	t.Cleanup(func() { killAndWait(t, cmd, exited, logFile) })

	client, err := NewClient(sock, 2*time.Second, 5*time.Second)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(client.CloseIdleConnections)

	pollReady(t, client, exited, &waitErr, logPath)
	return client, dir
}

// killAndWait terminates the VMM (if still running) and drains the Wait owned
// by the serving goroutine, so no process outlives the test.
func killAndWait(t *testing.T, cmd *exec.Cmd, exited <-chan struct{}, logFile *os.File) {
	t.Helper()
	if err := cmd.Process.Kill(); err != nil && !errors.Is(err, os.ErrProcessDone) {
		t.Errorf("kill firecracker: %v", err)
	}
	select {
	case <-exited:
	case <-time.After(10 * time.Second):
		t.Error("firecracker did not exit within 10s of Kill")
	}
	if err := logFile.Close(); err != nil {
		t.Error(err)
	}
}

// pollReady waits until the VMM answers GetVersion, failing fast with the
// process log if it exits during startup or misses the 15s deadline.
func pollReady(t *testing.T, client *Client, exited <-chan struct{}, waitErr *error, logPath string) {
	t.Helper()
	failIfExited := func() {
		select {
		case <-exited:
			t.Fatalf("firecracker exited during startup (%v):\n%s", *waitErr, readIntegrationLog(logPath))
		default:
		}
	}
	deadline := time.NewTimer(15 * time.Second)
	defer deadline.Stop()
	for {
		failIfExited()
		select {
		case <-deadline.C:
			t.Fatalf("firecracker did not answer within 15s:\n%s", readIntegrationLog(logPath))
		default:
		}
		ctx, cancel := context.WithTimeout(t.Context(), time.Second)
		_, err := client.GetVersion(ctx)
		cancel()
		if err == nil {
			return
		}
		failIfExited()
		select {
		case <-time.After(50 * time.Millisecond):
		case <-deadline.C:
			t.Fatalf("firecracker did not answer within 15s:\n%s", readIntegrationLog(logPath))
		}
	}
}

func readIntegrationLog(path string) string {
	// #nosec G304 -- path is the log inside this test's own MkdirTemp workspace.
	data, err := os.ReadFile(path)
	if err != nil {
		return fmt.Sprintf("(log unavailable: %v)", err)
	}
	return string(data)
}

func assertFault(t *testing.T, err error, wantSubstr string) {
	t.Helper()
	var apiErr *HTTPError
	if !errors.As(err, &apiErr) {
		t.Fatalf("expected HTTPError, got %v", err)
	}
	if apiErr.StatusCode != http.StatusBadRequest {
		t.Fatalf("expected HTTP 400, got %d (%q)", apiErr.StatusCode, apiErr.FaultMessage)
	}
	if !strings.Contains(apiErr.FaultMessage, wantSubstr) {
		t.Fatalf("fault_message %q does not contain %q", apiErr.FaultMessage, wantSubstr)
	}
}

// TestIntegrationVersionAndDescribe covers the success paths of GET /version
// and GET / against the real VMM.
func TestIntegrationVersionAndDescribe(t *testing.T) {
	client, _ := launchFirecracker(t)

	version, err := client.GetVersion(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if version.FirecrackerVersion != "1.17.0" {
		t.Errorf("version = %q, want pinned 1.17.0", version.FirecrackerVersion)
	}

	info, err := client.DescribeInstance(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	want := InstanceInfo{
		AppName:    "Firecracker",
		ID:         integrationInstanceID,
		State:      InstanceNotStarted,
		VMMVersion: "1.17.0",
	}
	if diff := cmp.Diff(want, info); diff != "" {
		t.Errorf("instance (-want +got):\n%s", diff)
	}
}

// TestIntegrationMachineConfig covers a valid PUT /machine-config (success)
// and the real fault_message shape of an invalid one (error path).
func TestIntegrationMachineConfig(t *testing.T) {
	client, _ := launchFirecracker(t)

	if err := client.ConfigureMachine(t.Context(), MachineConfig{VCPUCount: 2, MemSizeMiB: 256}); err != nil {
		t.Fatalf("valid machine config: %v", err)
	}
	smt := true
	err := client.ConfigureMachine(t.Context(), MachineConfig{VCPUCount: 3, MemSizeMiB: 256, SMT: &smt})
	assertFault(t, err, "Machine config error")
}

// TestIntegrationBootSourceAndDrive covers PUT /boot-source and
// PUT /drives/{id} against existing (empty) files (success), missing files
// (error path), and an InstanceStart that still cannot load the dummy
// kernel (error path only — no guest is booted).
func TestIntegrationBootSourceAndDrive(t *testing.T) {
	client, dir := launchFirecracker(t)

	kernel := filepath.Join(dir, "kernel.img")
	rootfs := filepath.Join(dir, "rootfs.ext4")
	for _, path := range []string{kernel, rootfs} {
		if err := os.WriteFile(path, nil, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	if err := client.ConfigureBootSource(t.Context(), BootSource{KernelImagePath: kernel}); err != nil {
		t.Fatalf("boot source with existing file: %v", err)
	}
	readOnly := false
	drive := Drive{ID: "root", IsRootDevice: true, PathOnHost: &rootfs, IsReadOnly: &readOnly}
	if err := client.ConfigureDrive(t.Context(), drive); err != nil {
		t.Fatalf("drive with existing file: %v", err)
	}

	assertFault(t,
		client.ConfigureBootSource(t.Context(), BootSource{KernelImagePath: filepath.Join(dir, "missing-kernel")}),
		"Boot source error")
	missing := filepath.Join(dir, "missing-rootfs")
	drive.PathOnHost = &missing
	assertFault(t, client.ConfigureDrive(t.Context(), drive), "Drive config error")

	assertFault(t, client.StartInstance(t.Context()), "Start microvm error")
}

// TestIntegrationActionsBeforeStart covers the error paths of InstanceStart
// (no kernel configured), Pause, Resume, and SendCtrlAltDel on a
// not-started instance. Success paths require a bootable guest and are out
// of scope for this suite.
func TestIntegrationActionsBeforeStart(t *testing.T) {
	client, _ := launchFirecracker(t)

	assertFault(t, client.StartInstance(t.Context()), "without kernel configuration")
	assertFault(t, client.PauseInstance(t.Context()), "not supported before starting")
	assertFault(t, client.ResumeInstance(t.Context()), "not supported before starting")
	assertFault(t, client.SendCtrlAltDel(t.Context()), "not supported before starting")
}

func TestIntegrationVsock(t *testing.T) {
	client, dir := launchFirecracker(t)
	path := filepath.Join(dir, "vs.sock")
	if err := client.ConfigureVsock(t.Context(), VsockConfig{GuestCID: 3, UDSPath: path}); err != nil {
		t.Fatalf("PUT /vsock rejected by Firecracker: %v", err)
	}
}
