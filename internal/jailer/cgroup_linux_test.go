package jailer

import (
	"context"
	"errors"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"golang.org/x/sys/unix"
)

func testLimits() ResourceLimits {
	return ResourceLimits{
		CPUQuota: 50 * time.Millisecond, CPUPeriod: 100 * time.Millisecond,
		MemoryBytes: 512 << 20, SwapBytes: 0, TaskLimit: 64,
	}
}

func TestResourcePolicyValidation(t *testing.T) {
	root := unifiedMount + "/ju-jail.service"
	for name, change := range map[string]func(*ResourceLimits){
		"quota":          func(l *ResourceLimits) { l.CPUQuota = time.Microsecond },
		"period":         func(l *ResourceLimits) { l.CPUPeriod = 2 * time.Second },
		"precision":      func(l *ResourceLimits) { l.CPUQuota += time.Nanosecond },
		"memory":         func(l *ResourceLimits) { l.MemoryBytes = 0 },
		"swap alignment": func(l *ResourceLimits) { l.SwapBytes = 1 },
		"tasks":          func(l *ResourceLimits) { l.TaskLimit = 0 },
	} {
		t.Run(name, func(t *testing.T) {
			limits := testLimits()
			change(&limits)
			if _, err := NewResourcePolicy(root, limits); err == nil {
				t.Fatal("accepted invalid limits")
			}
		})
	}
	for _, path := range []string{"", unifiedMount, "/tmp", root + "/../other.service"} {
		if _, err := NewResourcePolicy(path, testLimits()); err == nil {
			t.Errorf("accepted unsafe root %q", path)
		}
	}
	p, err := NewResourcePolicy(root, testLimits())
	if err != nil {
		t.Fatal(err)
	}
	if err := p.ValidateGuestMemory(512 << 20); err == nil {
		t.Fatal("accepted no headroom for VMM")
	}
	if err := p.ValidateGuestMemory(256 << 20); err != nil {
		t.Fatal(err)
	}
	args := Config{ID: "instance", Resources: p}.args()
	if !slices.Equal(args[len(args)-5:], []string{"--parent-cgroup", "ju-jail.service/instance", "--", "--api-sock", "/api.sock"}) || slices.Contains(args, "--cgroup") {
		t.Fatalf("incorrect attach arguments: %q", args)
	}
}

func TestDelegatedMountAndMembership(t *testing.T) {
	const mount = "1 0 0:1 / /sys/fs/cgroup rw - cgroup2 cgroup2 rw\n"
	root := unifiedMount + "/system.slice/ju-jail.service"
	if err := checkUnifiedMount(strings.NewReader(mount), root); err != nil {
		t.Fatal(err)
	}
	other := "2 1 0:1 /system.slice /sys/fs/cgroup/system.slice rw - cgroup2 cgroup2 rw\n"
	if err := checkUnifiedMount(strings.NewReader(mount+other), root); err == nil {
		t.Fatal("accepted an extra or bind-mounted cgroup hierarchy")
	}
	if err := checkSupervisorMembership(root, "0::/system.slice/ju-jail.service/runner\n"); err != nil {
		t.Fatal(err)
	}
	if err := checkSupervisorMembership(root, "0::/system.slice/another.service/runner\n"); err == nil {
		t.Fatal("accepted subtree belonging to another supervisor")
	}
}

func TestControllersRequireDelegatedDomain(t *testing.T) {
	parent, err := os.OpenRoot(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := parent.Close(); err != nil {
			t.Error(err)
		}
	})
	writeControl(t, parent, "cgroup.type", "domain")
	writeControl(t, parent, "cgroup.subtree_control", "cpu pids")
	if err := checkControllers(parent); !errors.Is(err, errControllerDisabled) {
		t.Fatalf("controller validation: %v", err)
	}
	writeControl(t, parent, "cgroup.subtree_control", "cpu memory pids")
	if err := checkControllers(parent); err != nil {
		t.Fatal(err)
	}
	if err := checkDelegatedParent(parent); err == nil {
		t.Fatal("accepted directory without systemd's delegation marker")
	}
}

func TestCgroupConfigurationAndMembershipFailClosed(t *testing.T) {
	g := fakeCgroup(t, t.TempDir(), "sandbox")
	writeControl(t, g.leaf, "cpu.max", "max 100000")
	if err := g.configure(t.Context(), testLimits().entries()); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("expected partial configuration error: %v", err)
	}
	for _, entry := range testLimits().entries() {
		writeControl(t, g.leaf, entry.name, "max")
	}
	if err := g.configure(t.Context(), testLimits().entries()); err != nil {
		t.Fatal(err)
	}
	writeControl(t, g.leaf, "cgroup.procs", "43\n")
	if err := g.verifyVMM(42, testLimits()); err == nil {
		t.Fatal("accepted another process")
	}
	writeControl(t, g.leaf, "cgroup.procs", "42\n")
	if err := g.verifyVMM(42, testLimits()); err != nil {
		t.Fatal(err)
	}
	writeControl(t, g.leaf, "memory.max", "max")
	if err := g.verifyVMM(42, testLimits()); err == nil {
		t.Fatal("accepted drifted limits")
	}
}

func TestCgroupConfigurationPropagatesPermissionDenied(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("Linux DAC permission test requires an unprivileged user")
	}
	g := fakeCgroup(t, t.TempDir(), "sandbox")
	if err := g.leaf.WriteFile("cpu.max", []byte("max 100000"), 0o400); err != nil {
		t.Fatal(err)
	}
	if err := g.configure(t.Context(), testLimits().entries()); !errors.Is(err, os.ErrPermission) {
		t.Fatalf("expected denied controller write: %v", err)
	}
}

func TestCgroupCleanupRetainsOwnershipUntilEmpty(t *testing.T) {
	g := fakeCgroup(t, t.TempDir(), "sandbox")
	writeControl(t, g.leaf, "cgroup.events", "populated 1\nfrozen 0\n")
	var workspaceReleased bool
	r := g.releaseBefore(func() error {
		workspaceReleased = true
		return nil
	})
	p := completedProcess(r)
	for range 2 {
		exit, err := p.Stop(t.Context())
		if err == nil || !exit.Exited || exit.ResourcesReleased || workspaceReleased {
			t.Fatalf("occupied group released: %+v, %v", exit, err)
		}
	}
	writeControl(t, g.leaf, "cgroup.events", "populated 0\nfrozen 0\n")
	// An ordinary fixture directory cannot rmdir with its fake attributes.
	// Remove the fixture attribute after testing the real occupancy guard.
	if err := g.removeEmpty(); !errors.Is(err, os.ErrExist) {
		t.Fatalf("unexpected removal result on nonempty fixture: %v", err)
	}
	finishFakeCgroupRelease(t, g, p)
	if !workspaceReleased {
		t.Fatal("workspace was not released after the cgroup")
	}
}

// Serve the final cgroup.events read through a pipe whose name disappears
// before EOF, like virtual attributes that do not count as directory entries
// for kernfs rmdir. A test deadline bounds the observation, not the worker.
func finishFakeCgroupRelease(t *testing.T, g *cgroup, p *Process) {
	t.Helper()
	const name = "cgroup.events"
	if err := g.leaf.Remove(name); err != nil {
		t.Fatal(err)
	}
	if err := unix.Mkfifo(filepath.Join(g.leaf.Name(), name), 0o600); err != nil {
		t.Fatal(err)
	}
	// Model an in-flight cleanup from the reaper before observing it with
	// Stop. The worker is pinned even if the caller's timer has fired.
	p.mu.Lock()
	p.beginRelease()
	p.mu.Unlock()
	ctx, cancel := context.WithTimeout(t.Context(), 25*time.Millisecond)
	defer cancel()
	exit, err := p.Stop(ctx)
	if !errors.Is(err, context.DeadlineExceeded) || exit.ResourcesReleased {
		t.Fatalf("expected pending cleanup after deadline: %+v, %v", exit, err)
	}
	writer, err := g.leaf.OpenFile(name, os.O_WRONLY, 0)
	if err != nil {
		t.Fatal(err)
	}
	removeErr := g.leaf.Remove(name)
	_, writeErr := io.WriteString(writer, "populated 0\n")
	if err := errors.Join(removeErr, writeErr, writer.Close()); err != nil {
		t.Fatal(err)
	}
	exit, err = p.Stop(t.Context())
	if err != nil || !exit.Exited || !exit.ResourcesReleased {
		t.Fatalf("cleanup did not recover: %+v, %v", exit, err)
	}
	if exit, err := p.Stop(t.Context()); err != nil || !exit.ResourcesReleased {
		t.Fatalf("repeated cleanup changed the result: %+v, %v", exit, err)
	}
}

func TestCgroupCollisionAndIdentityIsolation(t *testing.T) {
	base := t.TempDir()
	a, b := fakeCgroup(t, base, "a"), fakeCgroup(t, base, "b")
	other, err := os.OpenRoot(base)
	if err != nil {
		t.Fatal(err)
	}
	if duplicate, err := newCgroup(other, "a"); duplicate != nil || !errors.Is(err, os.ErrExist) {
		t.Fatalf("did not reject duplicate: %v", err)
	}
	writeControl(t, b.leaf, "cgroup.events", "populated 0\n")
	if err := a.parent.Rename("a", "saved"); err != nil {
		t.Fatal(err)
	}
	if err := a.parent.Mkdir("a", 0o700); err != nil {
		t.Fatal(err)
	}
	if err := a.release(); !errors.Is(err, errCgroupIdentity) {
		t.Fatalf("accepted replaced leaf: %v", err)
	}
	if _, err := b.parent.Stat("b"); err != nil {
		t.Fatalf("sibling mutated: %v", err)
	}
}

func TestConcurrentCgroupReservations(t *testing.T) {
	base := t.TempDir()
	results := make(chan error, 2)
	var wg sync.WaitGroup
	for _, id := range []string{"one", "two"} {
		wg.Go(func() {
			parent, err := os.OpenRoot(base)
			if err != nil {
				results <- err
				return
			}
			g, err := newCgroup(parent, id)
			if g != nil {
				err = errors.Join(err, g.parent.Close())
				if g.leaf != nil {
					err = errors.Join(err, g.leaf.Close())
				}
			}
			results <- err
		})
	}
	wg.Wait()
	for range 2 {
		if err := <-results; err != nil {
			t.Fatal(err)
		}
	}
}

func TestCgroupRecoveryRejectsDescendants(t *testing.T) {
	group := fakeCgroup(t, t.TempDir(), "sandbox")
	writeControl(t, group.leaf, "cgroup.events", "populated 1\n")
	writeControl(t, group.leaf, "cgroup.kill", "")
	if err := group.leaf.Mkdir("unexpected", 0o700); err != nil {
		t.Fatal(err)
	}
	if err := group.recover(t.Context()); err == nil {
		t.Fatal("recovery accepted a cgroup with descendants")
	}
	if data, err := group.leaf.ReadFile("cgroup.kill"); err != nil || len(data) != 0 {
		t.Fatalf("recovery signaled an unexpected subtree: %q, %v", data, err)
	}
}

func fakeCgroup(t *testing.T, base, id string) *cgroup {
	t.Helper()
	parent, err := os.OpenRoot(base)
	if err != nil {
		t.Fatal(err)
	}
	g, err := newCgroup(parent, id)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if !g.removed {
			if err := errors.Join(g.leaf.Close(), g.parent.Close()); err != nil {
				t.Error(err)
			}
		}
	})
	return g
}

func writeControl(t *testing.T, root *os.Root, name, value string) {
	t.Helper()
	if err := root.WriteFile(name, []byte(value), 0o600); err != nil {
		t.Fatal(err)
	}
}
