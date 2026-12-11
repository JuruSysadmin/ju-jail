//go:build jailer_integration

package jailer

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"syscall"
	"testing"
	"time"

	"runner/internal/firecracker"
)

func TestRealJailer(t *testing.T) {
	if os.Geteuid() != 0 {
		t.Skip("real jailer smoke requires a privileged host session")
	}
	jailerPath, err := smokeExecutable("JU_JAIL_SMOKE_JAILER", "jailer")
	if err != nil {
		t.Fatal(err)
	}
	vmm, err := smokeExecutable("JU_JAIL_SMOKE_FIRECRACKER", "firecracker")
	if err != nil {
		t.Fatal(err)
	}
	uid, err := strconv.ParseUint(os.Getenv("JU_JAIL_SMOKE_UID"), 10, 32)
	if err != nil {
		t.Fatal(err)
	}
	gid, err := strconv.ParseUint(os.Getenv("JU_JAIL_SMOKE_GID"), 10, 32)
	if err != nil {
		t.Fatal(err)
	}
	base, err := os.MkdirTemp("/tmp", "jj-real-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := os.Remove(filepath.Join(base, socketGenerationFile)); err != nil && !errors.Is(err, os.ErrNotExist) {
			t.Error(err)
		}
		if err := os.Remove(base); err != nil {
			t.Error(err)
		}
	})
	c := Config{
		ID:              "smoke",
		BaseDir:         base,
		JailerPath:      jailerPath,
		FirecrackerPath: vmm,
		UID:             uint32(uid),
		GID:             uint32(gid),
		StartupTimeout:  10 * time.Second,
		ShutdownTimeout: 3 * time.Second,
	}
	p, err := Start(t.Context(), c)
	// Start can return ownership together with an error if rollback is pending.
	// Register recovery before Fatal, including on that partial-start path.
	cleanupRealJailer(t, p, c)
	if err != nil {
		t.Fatal(err)
	}
	client, err := firecracker.NewClient(p.SocketPath(), time.Second, time.Second)
	if err != nil {
		t.Fatal(err)
	}
	defer client.CloseIdleConnections()
	version, err := client.GetVersion(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if version.FirecrackerVersion != "1.17.0" {
		t.Fatalf("unexpected version %q", version.FirecrackerVersion)
	}
}

// Start validates explicit paths, including the ownership of all components.
func smokeExecutable(variable, name string) (string, error) {
	if path, ok := os.LookupEnv(variable); ok {
		return path, nil
	}
	return exec.LookPath(name)
}

func cleanupRealJailer(t *testing.T, p *Process, c Config) {
	t.Helper()
	if p == nil {
		return
	}
	t.Cleanup(func() {
		// Test cleanup must survive cancellation of the test context.
		ctx, cancel := context.WithTimeout(context.WithoutCancel(t.Context()), 7*time.Second)
		defer cancel()
		exit, err := p.Stop(ctx)
		if err != nil {
			t.Error(err)
		}
		if !exit.Exited || !exit.ResourcesReleased {
			t.Errorf("incomplete shutdown: %+v", exit)
		}
		if p.child != nil {
			if err := p.child.Signal(syscall.Signal(0)); !errors.Is(err, os.ErrProcessDone) {
				t.Errorf("process not reaped: %v", err)
			}
		}
		absent(t, c)
	})
}
