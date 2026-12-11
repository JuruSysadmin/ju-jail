//go:build first_boot_integration

package sandbox

import (
	"context"
	"errors"
	"io"
	"os"
	"os/signal"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"runner/internal/jailer"
)

func TestRealFirstBoot(t *testing.T) {
	if os.Geteuid() != 0 {
		t.Skip("first boot requires a privileged Linux host")
	}
	ctx, signals := signal.NotifyContext(t.Context(), os.Interrupt, syscall.SIGTERM)
	defer signals()
	delegated := smokeEnv(t, "JU_JAIL_BOOT_CGROUP_ROOT")
	spec := smokeSpec(t)
	m := smokeManager(t, delegated, oneSandbox())
	verifyRealRollback(t, ctx, m, spec)
	assertLeafRemoved(t, delegated, spec.ID)
	s, evidence, err := m.Start(ctx, spec)
	registerCleanup(t, ctx, s)
	if err != nil {
		t.Fatal(err)
	}
	if !evidence.VMMStarted || !evidence.InstanceStarted || !evidence.UserspaceObserved {
		t.Fatalf("incomplete boot evidence: %+v", evidence)
	}
	t.Logf("VMM API readiness=%s; InstanceStart request to systemd multi-user target=%s", evidence.VMMReady, evidence.Userspace)
	assertEffectiveLimits(t, delegated, spec.ID)
	assertStopped(t, t.Context(), s)
	assertLeafRemoved(t, delegated, spec.ID)
	if err := checkArtifact(t.Context(), spec.RootFS, io.Discard, spec.Profile.rootFS); err != nil {
		t.Fatalf("base rootfs changed: %v", err)
	}
}

func TestRealResourceAdmission(t *testing.T) {
	if os.Geteuid() != 0 {
		t.Skip("resource admission smoke requires a privileged Linux host")
	}
	ctx, signals := signal.NotifyContext(t.Context(), os.Interrupt, syscall.SIGTERM)
	defer signals()
	delegated := smokeEnv(t, "JU_JAIL_BOOT_CGROUP_ROOT")
	m := smokeManager(t, delegated, Capacity{MaxSandboxes: 2, CPUMillicores: 2000, HostMemoryBytes: 2 * sandboxHostMemory})
	spec := smokeSpec(t)
	spec.ID, spec.TTL = "admission-expiring", 45*time.Second
	expiring := bootAdmitted(t, ctx, m, spec)
	expiringID := spec.ID
	spec.ID, spec.TTL = "admission-retained", 0
	retained := bootAdmitted(t, ctx, m, spec)
	retainedID := spec.ID
	assertEffectiveLimits(t, delegated, expiringID)
	assertEffectiveLimits(t, delegated, retainedID)

	spec.ID = "admission-next"
	next, _, err := m.Start(ctx, spec)
	registerCleanup(t, ctx, next)
	var denied *CapacityError
	if next != nil || !errors.As(err, &denied) {
		t.Fatalf("expected third sandbox to be denied: %v", err)
	}
	assertSmokeResourcesRemoved(t, delegated, spec.BaseDir, spec.ID)
	t.Log("two live sandboxes admitted; third denied without acquiring resources")

	expiry, cancel := context.WithTimeout(ctx, time.Minute)
	defer cancel()
	exit, err := expiring.Wait(expiry)
	if err != nil || !exit.Reaped || !exit.Released {
		t.Fatalf("expiration did not reap and release the sandbox: %+v; %v", exit, err)
	}
	assertSmokeResourcesRemoved(t, delegated, spec.BaseDir, expiringID)
	t.Log("automatic expiration reaped the VMM and removed its cgroup and workspace")

	next = bootAdmitted(t, ctx, m, spec)
	assertEffectiveLimits(t, delegated, spec.ID)
	t.Log("capacity was returned after release and a new sandbox reached userspace")
	assertStopped(t, ctx, next)
	assertStopped(t, ctx, retained)
	assertSmokeResourcesRemoved(t, delegated, spec.BaseDir, spec.ID)
	assertSmokeResourcesRemoved(t, delegated, spec.BaseDir, retainedID)
	if err := checkArtifact(ctx, spec.RootFS, io.Discard, spec.Profile.rootFS); err != nil {
		t.Fatalf("base rootfs changed: %v", err)
	}
	t.Log("remaining sandboxes reaped and released; base rootfs SHA-256 unchanged")
}

func smokeManager(t *testing.T, delegated string, capacity Capacity) *Manager {
	t.Helper()
	capacity.DefaultTTL, capacity.MaxTTL = 2*time.Minute, 3*time.Minute
	m, err := NewManager(delegated, capacity)
	if err != nil {
		t.Fatal(err)
	}
	return m
}

func bootAdmitted(t *testing.T, ctx context.Context, m *Manager, spec Spec) *Sandbox {
	t.Helper()
	s, evidence, err := m.Start(ctx, spec)
	registerCleanup(t, ctx, s)
	if err != nil || !evidence.UserspaceObserved {
		t.Fatalf("%s did not reach userspace: %+v; %v", spec.ID, evidence, err)
	}
	t.Logf("%s: VMM API readiness=%s; InstanceStart to userspace=%s", spec.ID, evidence.VMMReady, evidence.Userspace)
	return s
}

func assertSmokeResourcesRemoved(t *testing.T, delegated, workspace, id string) {
	t.Helper()
	assertLeafRemoved(t, delegated, id)
	if _, err := os.Lstat(filepath.Join(workspace, id)); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("workspace for %s was not removed: %v", id, err)
	}
}

func verifyRealRollback(t *testing.T, ctx context.Context, m *Manager, spec Spec) {
	t.Helper()
	spec.Profile.kernel.SHA256 = strings.Repeat("0", 64)
	s, _, err := m.Start(ctx, spec)
	registerCleanup(t, ctx, s)
	if s != nil || err == nil || !strings.Contains(err.Error(), "SHA-256 mismatch") {
		t.Fatalf("expected verified rollback for altered digest: %v", err)
	}
	if _, err := os.Lstat(filepath.Join(spec.BaseDir, spec.ID)); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("partial workspace survived rollback: %v", err)
	}
	t.Log("rollback removed the workspace after a failed integrity check")
}

func registerCleanup(t *testing.T, ctx context.Context, s *Sandbox) {
	t.Helper()
	if s == nil {
		return
	}
	t.Cleanup(func() {
		// Test cleanup must remain available after a terminal signal.
		cleanup, cancel := context.WithTimeout(context.WithoutCancel(ctx), 20*time.Second)
		defer cancel()
		assertStopped(t, cleanup, s)
	})
}

func assertStopped(t *testing.T, ctx context.Context, s *Sandbox) {
	t.Helper()
	exit, err := s.Stop(ctx)
	if err != nil || !exit.Reaped || !exit.Released {
		t.Errorf("shutdown did not complete: %+v; %v", exit, err)
	}
}

func smokeSpec(t *testing.T) Spec {
	t.Helper()
	f, err := os.Open(smokeEnv(t, "JU_JAIL_BOOT_MANIFEST")) // #nosec G304 -- explicit trusted operator manifest for opt-in integration.
	if err != nil {
		t.Fatal(err)
	}
	profile, err := ReadProfile(f)
	if err := errors.Join(err, f.Close()); err != nil {
		t.Fatal(err)
	}
	dir, err := os.MkdirTemp(smokeEnv(t, "JU_JAIL_BOOT_WORK_PARENT"), "jj-boot-")
	if err != nil {
		t.Fatal(err)
	}
	t.Logf("workspace base: %s", dir)
	t.Cleanup(func() {
		// Generation state belongs to the private base, not any
		// individual sandbox. Remove only that file before checking that
		// all instance workspaces were released.
		if err := os.Remove(filepath.Join(dir, ".socket-generation")); err != nil && !errors.Is(err, os.ErrNotExist) {
			t.Error(err)
		}
		if err := os.Remove(dir); err != nil {
			t.Error(err)
		}
	})
	return Spec{
		ID: "first-boot", BaseDir: dir, Profile: profile,
		Resources:   jailer.ResourceLimits{CPUQuota: 100 * time.Millisecond, CPUPeriod: 100 * time.Millisecond, MemoryBytes: sandboxHostMemory, TaskLimit: 64},
		Firecracker: smokeEnv(t, "JU_JAIL_SMOKE_FIRECRACKER"),
		Jailer:      smokeEnv(t, "JU_JAIL_SMOKE_JAILER"),
		Kernel:      smokeEnv(t, "JU_JAIL_BOOT_KERNEL"), RootFS: smokeEnv(t, "JU_JAIL_BOOT_ROOTFS"),
		UID: smokeID(t, "JU_JAIL_SMOKE_UID"), GID: smokeID(t, "JU_JAIL_SMOKE_GID"),
		VMMTimeout: 15 * time.Second, BootTimeout: 90 * time.Second, ShutdownTimeout: 5 * time.Second,
	}
}

func assertEffectiveLimits(t *testing.T, delegated, id string) {
	t.Helper()
	leaf, err := os.OpenRoot(filepath.Join(delegated, id))
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		if err := leaf.Close(); err != nil {
			t.Error(err)
		}
	}()
	for name, expected := range map[string]string{
		"cpu.max": "100000 100000", "memory.max": "536870912", "memory.swap.max": "0", "pids.max": "64",
	} {
		value, err := leaf.ReadFile(name)
		if err != nil || strings.Join(strings.Fields(string(value)), " ") != expected {
			t.Fatalf("unexpected %s: %q, %v", name, value, err)
		}
	}
	procs, err := leaf.ReadFile("cgroup.procs")
	if err != nil {
		t.Fatal(err)
	}
	pid, err := strconv.ParseUint(strings.TrimSpace(string(procs)), 10, 32)
	if err != nil || pid == 0 {
		t.Fatalf("expected one VMM in the cgroup: %v", err)
	}
	exe, err := os.Readlink(filepath.Join("/proc", strconv.FormatUint(pid, 10), "exe"))
	if err != nil || filepath.Base(exe) != "firecracker" {
		t.Fatalf("cgroup member is not Firecracker: %v", err)
	}
	t.Log("Firecracker membership and all four cgroup v2 limits verified")
}

func assertLeafRemoved(t *testing.T, delegated, id string) {
	t.Helper()
	if _, err := os.Lstat(filepath.Join(delegated, id)); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("cgroup leaf was not removed: %v", err)
	}
}

func smokeEnv(t *testing.T, name string) string {
	t.Helper()
	value := os.Getenv(name)
	if value == "" {
		t.Fatalf("missing %s", name)
	}
	return value
}

func smokeID(t *testing.T, name string) uint32 {
	t.Helper()
	value, err := strconv.ParseUint(smokeEnv(t, name), 10, 32)
	if err != nil {
		t.Fatal(err)
	}
	return uint32(value)
}
