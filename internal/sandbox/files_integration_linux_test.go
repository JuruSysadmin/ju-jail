//go:build first_boot_integration

package sandbox

import (
	"bytes"
	"context"
	"errors"
	"io"
	"io/fs"
	"os"
	"os/signal"
	"syscall"
	"testing"
)

func TestRealGuestFiles(t *testing.T) {
	if os.Geteuid() != 0 {
		t.Skip("guest file smoke requires a privileged KVM host")
	}
	ctx, stop := signal.NotifyContext(t.Context(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	delegated := smokeEnv(t, "JU_JAIL_BOOT_CGROUP_ROOT")
	base := smokeSpec(t)
	m := smokeManager(t, delegated, Capacity{MaxSandboxes: 2, CPUMillicores: 2000, HostMemoryBytes: 2 * sandboxHostMemory})
	a, b := base, base
	a.ID, b.ID = "guest-files-a", "guest-files-b"
	a.Profile = smokeAgentProfile(t)
	if !a.Profile.agentFiles {
		t.Fatal("smoke requires an image advertising workspace files")
	}
	a.RootFS = smokeEnv(t, "JU_JAIL_AGENT_ROOTFS")
	b.Profile, b.RootFS = a.Profile, a.RootFS
	first, second := bootAgent(t, ctx, m, delegated, a), bootAgent(t, ctx, m, delegated, b)
	checkFileSmokeTransfer(t, ctx, first, second)
	checkFileSmokeStorageErrors(t, ctx, first)
	oldAPI, oldGuest := generationEndpoints(t, a, a.ID)
	assertStopped(t, ctx, first)
	assertStopped(t, ctx, second)
	assertSmokeResourcesRemoved(t, delegated, a.BaseDir, a.ID)
	assertSmokeResourcesRemoved(t, delegated, b.BaseDir, b.ID)

	first, second = bootAgent(t, ctx, m, delegated, a), bootAgent(t, ctx, m, delegated, b)
	newAPI, newGuest := generationEndpoints(t, a, a.ID)
	assertOldEndpointsAbsent(t, oldAPI, oldGuest, newAPI, newGuest)
	for _, s := range []*Sandbox{first, second} {
		if _, err := s.ReadFile(ctx, "result.txt"); !errors.Is(err, fs.ErrNotExist) {
			t.Fatalf("reused ID has an old workspace: %v", err)
		}
		assertStopped(t, ctx, s)
	}
	assertSmokeResourcesRemoved(t, delegated, a.BaseDir, a.ID)
	assertSmokeResourcesRemoved(t, delegated, b.BaseDir, b.ID)
	if err := checkArtifact(ctx, base.RootFS, io.Discard, base.Profile.rootFS); err != nil {
		t.Fatalf("base rootfs changed: %v", err)
	}
	if err := checkArtifact(ctx, a.RootFS, io.Discard, a.Profile.rootFS); err != nil {
		t.Fatalf("derived rootfs changed: %v", err)
	}
	t.Log("both IDs reused after reap and reservation release; base and derived rootfs digests preserved")
}

func checkFileSmokeTransfer(t *testing.T, ctx context.Context, first, second *Sandbox) {
	t.Helper()
	script := []byte("set -eu\nprintf 'resultado\\n' > result.txt\ncat input.bin > result.bin\n")
	binary := bytes.Repeat([]byte{0, 255, 128, 10}, MaxFileBytes/4)
	mustWriteSmokeFile(t, ctx, first, "main.sh", script)
	mustWriteSmokeFile(t, ctx, first, "input.bin", binary)
	runFileSmokeCommand(t, ctx, first, "/bin/sh", "main.sh")
	assertSmokeFile(t, ctx, first, "result.txt", []byte("resultado\n"))
	assertSmokeFile(t, ctx, first, "result.bin", binary)
	if _, err := second.ReadFile(ctx, "result.txt"); !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("workspace file was visible in another guest: %v", err)
	}
	mustWriteSmokeFile(t, ctx, second, "result.txt", []byte("isolado"))
	assertSmokeFile(t, ctx, first, "result.txt", []byte("resultado\n"))
	assertSmokeFile(t, ctx, second, "result.txt", []byte("isolado"))
	mustWriteSmokeFile(t, ctx, first, "empty", nil)
	assertSmokeFile(t, ctx, first, "empty", nil)
	for _, name := range []string{"../outside", "/etc/passwd", "a/../../outside"} {
		if err := first.WriteFile(ctx, name, nil); !errors.Is(err, ErrFilePath) {
			t.Fatalf("out-of-bounds write %q: %v", name, err)
		}
		if _, err := first.ReadFile(ctx, name); !errors.Is(err, ErrFilePath) {
			t.Fatalf("out-of-bounds read %q: %v", name, err)
		}
	}
	t.Log("script executed in guest workspace; textual, binary and empty files verified; two live workspaces isolated")
}

func checkFileSmokeStorageErrors(t *testing.T, ctx context.Context, s *Sandbox) {
	t.Helper()
	runFileSmokeCommand(t, ctx, s, "/bin/sh", "-eu", "-c", `
ln -s /etc/passwd symlink
ln result.txt hardlink
mkfifo fifo
touch unreadable
chmod 000 unreadable
mkdir readonly
chmod 0555 readonly
head -c 16385 /dev/zero > oversized
`)
	for _, fixture := range []struct {
		name string
		want error
	}{
		{"symlink", ErrFileType},
		{"hardlink", ErrFileType},
		{"fifo", ErrFileType},
		{"unreadable", fs.ErrPermission},
		{"oversized", ErrFileLimit},
	} {
		if _, err := s.ReadFile(ctx, fixture.name); !errors.Is(err, fixture.want) {
			t.Fatalf("read %s: %v, want %v", fixture.name, err, fixture.want)
		}
	}
	if err := s.WriteFile(ctx, "readonly/blocked", []byte("data")); !errors.Is(err, fs.ErrPermission) {
		t.Fatalf("write in unwritable directory: %v", err)
	}
	mustWriteSmokeFile(t, ctx, s, "retain", []byte("original"))
	runFileSmokeCommand(t, ctx, s, "/bin/sh", "-eu", "-c", `
if dd if=/dev/zero of=fill bs=1M count=97 2>full.err; then exit 10; fi
`)
	if err := s.WriteFile(ctx, "retain", []byte("would replace")); !errors.Is(err, ErrFileNoSpace) {
		t.Fatalf("full workspace: %v", err)
	}
	assertSmokeFile(t, ctx, s, "retain", []byte("original"))
	runFileSmokeCommand(t, ctx, s, "/bin/rm", "fill")
	mustWriteSmokeFile(t, ctx, s, "retain", []byte("recuperado"))
	assertSmokeFile(t, ctx, s, "retain", []byte("recuperado"))
	t.Log("file types, permissions, size limit and full tmpfs rejected; old contents survive failed replacement")
}

func runFileSmokeCommand(t *testing.T, ctx context.Context, s *Sandbox, executable string, args ...string) {
	t.Helper()
	result, err := s.Exec(ctx, Command{Path: executable, Dir: WorkspaceDir, Args: args})
	if err != nil || result.ExitCode != 0 {
		t.Fatalf("guest command %s: exit=%d %v", executable, result.ExitCode, err)
	}
}

func mustWriteSmokeFile(t *testing.T, ctx context.Context, s *Sandbox, name string, data []byte) {
	t.Helper()
	if err := s.WriteFile(ctx, name, data); err != nil {
		t.Fatalf("write %s: %v", name, err)
	}
}

func assertSmokeFile(t *testing.T, ctx context.Context, s *Sandbox, name string, want []byte) {
	t.Helper()
	got, err := s.ReadFile(ctx, name)
	if err != nil || !bytes.Equal(got, want) {
		t.Fatalf("read %s: got %d of %d bytes: %v", name, len(got), len(want), err)
	}
}

func assertOldEndpointsAbsent(t *testing.T, oldAPI, oldGuest, newAPI, newGuest string) {
	t.Helper()
	if oldAPI == newAPI || oldGuest == newGuest {
		t.Fatal("reused sandbox ID reused a physical socket")
	}
	for _, name := range []string{oldAPI, oldGuest} {
		if _, err := os.Lstat(name); !errors.Is(err, fs.ErrNotExist) {
			t.Fatalf("old endpoint remains visible: %v", err)
		}
	}
}
