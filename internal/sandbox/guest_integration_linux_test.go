//go:build first_boot_integration

package sandbox

import (
	"context"
	"errors"
	"io"
	"os"
	"os/signal"
	"path/filepath"
	"syscall"
	"testing"
	"time"
)

func TestRealGuestAgent(t *testing.T) {
	if os.Geteuid() != 0 {
		t.Skip("guest agent smoke requires a privileged Linux host")
	}
	ctx, stop := signal.NotifyContext(t.Context(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	delegated := smokeEnv(t, "JU_JAIL_BOOT_CGROUP_ROOT")
	base := smokeSpec(t)
	if base.Profile.agent {
		t.Fatal("base smoke manifest already selects an agent image")
	}
	m := smokeManager(t, delegated, Capacity{MaxSandboxes: 2, CPUMillicores: 2000, HostMemoryBytes: 2 * sandboxHostMemory})
	verifyMissingAgentRollback(t, ctx, m, delegated, base)

	spec := base
	spec.Profile = smokeAgentProfile(t)
	spec.RootFS = smokeEnv(t, "JU_JAIL_AGENT_ROOTFS")
	spec.ID = "agent-first"
	first := bootAgent(t, ctx, m, delegated, spec)
	spec.ID = "agent-second"
	second := bootAgent(t, ctx, m, delegated, spec)
	assertAgentSocket(t, base, "agent-first")
	t.Log("two independent readiness handshakes on separate private Unix sockets")

	assertStopped(t, ctx, first)
	assertSmokeResourcesRemoved(t, delegated, base.BaseDir, "agent-first")
	assertAgentSocket(t, base, "agent-second")
	spec.ID = "agent-first"
	reused := bootAgent(t, ctx, m, delegated, spec)
	assertStopped(t, ctx, reused)
	assertStopped(t, ctx, second)
	assertSmokeResourcesRemoved(t, delegated, base.BaseDir, "agent-first")
	assertSmokeResourcesRemoved(t, delegated, base.BaseDir, "agent-second")
	if err := checkArtifact(ctx, base.RootFS, io.Discard, base.Profile.rootFS); err != nil {
		t.Fatalf("base rootfs changed: %v", err)
	}
	t.Log("reap, socket and cgroup cleanup, ID reuse and base rootfs integrity verified")
}

func verifyMissingAgentRollback(t *testing.T, ctx context.Context, m *Manager, delegated string, spec Spec) {
	t.Helper()
	// The approved base boots normally but contains no agent. Require the
	// transport on this exact rootfs to exercise readiness rollback.
	spec.Profile.agent = true
	spec.ID = "agent-first"
	spec.BootTimeout = 15 * time.Second
	s, evidence, err := m.Start(ctx, spec)
	registerCleanup(t, ctx, s)
	if s != nil || !evidence.UserspaceObserved || evidence.AgentReady || !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("missing agent did not roll back after userspace: %+v, %v", evidence, err)
	}
	assertSmokeResourcesRemoved(t, delegated, spec.BaseDir, spec.ID)
	t.Log("missing guest agent timed out after userspace and rolled back the instance")
}

func smokeAgentProfile(t *testing.T) Profile {
	t.Helper()
	f, err := os.Open(smokeEnv(t, "JU_JAIL_AGENT_MANIFEST")) // #nosec G304 -- explicit operator manifest for opt-in integration.
	if err != nil {
		t.Fatal(err)
	}
	p, err := ReadProfile(f)
	if err := errors.Join(err, f.Close()); err != nil {
		t.Fatal(err)
	}
	if !p.agent {
		t.Fatal("smoke requires a manifest selecting the derived guest image")
	}
	return p
}

func bootAgent(t *testing.T, ctx context.Context, m *Manager, delegated string, spec Spec) *Sandbox {
	t.Helper()
	s, evidence, err := m.Start(ctx, spec)
	registerCleanup(t, ctx, s)
	if err != nil || !evidence.AgentReady || !evidence.UserspaceObserved {
		t.Fatalf("%s did not reach agent readiness: %+v, %v", spec.ID, evidence, err)
	}
	t.Logf("%s: VMM=%s, userspace=%s, guest agent=%s, handshake=%s",
		spec.ID, evidence.VMMReady, evidence.Userspace, evidence.AgentReadyAfterStart, evidence.AgentHandshake)
	assertEffectiveLimits(t, delegated, spec.ID)
	assertAgentSocket(t, spec, spec.ID)
	return s
}

func assertAgentSocket(t *testing.T, spec Spec, id string) {
	t.Helper()
	_, _ = generationEndpoints(t, spec, id)
}

func generationEndpoints(t *testing.T, spec Spec, id string) (string, string) {
	t.Helper()
	root := filepath.Join(spec.BaseDir, id, filepath.Base(spec.Firecracker), id, "root")
	entries, err := os.ReadDir(root)
	if err != nil {
		t.Fatal(err)
	}
	var api, guest string
	for _, entry := range entries {
		name := entry.Name()
		if entry.Type()&os.ModeSocket == 0 || len(name) != 8 {
			continue
		}
		switch name[0] {
		case 'a':
			api = filepath.Join(root, name)
		case 'v':
			guest = filepath.Join(root, name)
		}
	}
	if api == "" || guest == "" {
		t.Fatalf("missing generation endpoints for %s", id)
	}
	return api, guest
}
