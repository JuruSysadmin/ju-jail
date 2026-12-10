//go:build jailer_integration

package jailer

import (
	"os"
	"os/exec"
	"strconv"
	"testing"
	"time"

	"runner/internal/firecracker"
)

func TestRealJailer(t *testing.T) {
	if os.Geteuid() != 0 {
		t.Skip("real jailer smoke requires a privileged host session")
	}
	jailerPath, err := exec.LookPath("jailer")
	if err != nil {
		t.Fatal(err)
	}
	vmm, err := exec.LookPath("firecracker")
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
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		if _, err := p.Stop(t.Context()); err != nil {
			t.Error(err)
		}
		absent(t, c)
	}()
	client, err := firecracker.NewClient(c.socket(), time.Second, time.Second)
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
