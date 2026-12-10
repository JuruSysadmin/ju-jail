package sandbox

import (
	"os"
	"strings"
	"testing"
	"time"

	"runner/internal/jailer"
)

func TestFirstBootProfile(t *testing.T) {
	raw, err := os.ReadFile("../../docs/first-boot-artifacts.json")
	if err != nil {
		t.Fatal(err)
	}
	profile, err := ReadProfile(strings.NewReader(string(raw)))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := ReadProfile(strings.NewReader(strings.Replace(string(raw), `"networking": false`, `"networking": true`, 1))); err == nil {
		t.Fatal("accepted networking in first boot profile")
	}
	spec := Spec{
		ID: "first-boot", UID: 943, GID: 943,
		Profile: profile, BaseDir: "/var/lib/ju-jail", Firecracker: "/opt/firecracker",
		Jailer: "/opt/jailer", Kernel: "/var/lib/guest/kernel", RootFS: "/var/lib/guest/disk",
		VMMTimeout: time.Second, BootTimeout: time.Second, ShutdownTimeout: time.Second,
	}
	spec.Resources = jailer.ResourceLimits{
		CPUQuota: 100 * time.Millisecond, CPUPeriod: 100 * time.Millisecond,
		MemoryBytes: 512 << 20, TaskLimit: 64,
	}
	if err := spec.validate(); err != nil {
		t.Fatal(err)
	}
	spec.Kernel = "relative/kernel"
	if err := spec.validate(); err == nil {
		t.Fatal("accepted relative kernel path")
	}
}
