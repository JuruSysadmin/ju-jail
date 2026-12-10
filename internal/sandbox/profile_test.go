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

func TestGuestAgentProfileSelectsVerifiedDerivedDisk(t *testing.T) {
	raw, err := os.ReadFile("../../docs/first-boot-artifacts.json")
	if err != nil {
		t.Fatal(err)
	}
	manifest := string(raw)
	withProtocol := strings.Replace(manifest, `"networking": false`, `"networking": false, "guest_agent_protocol": 1`, 1)
	derived := strings.Repeat("a", 64)
	entry := `{"role":"ubuntu_guest_agent_ext4","sha256":"` + derived + `","size_bytes":1073741824},`
	withImage := strings.Replace(withProtocol, `"artifacts": [`, `"artifacts": [`+entry, 1)

	p, err := ReadProfile(strings.NewReader(withImage))
	if err != nil || !p.agent || p.rootFS.SHA256 != derived {
		t.Fatalf("derived profile: %+v, %v", p, err)
	}
	for _, invalid := range []string{
		withProtocol,
		strings.Replace(withImage, `, "guest_agent_protocol": 1`, "", 1),
		strings.Replace(withImage, `"guest_agent_protocol": 1`, `"guest_agent_protocol": 2`, 1),
		strings.Replace(withImage, derived, "invalid", 1),
	} {
		if _, err := ReadProfile(strings.NewReader(invalid)); err == nil {
			t.Fatal("accepted incomplete or unsupported agent profile")
		}
	}
}
