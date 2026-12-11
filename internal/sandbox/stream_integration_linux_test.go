//go:build first_boot_integration

package sandbox

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"io"
	"io/fs"
	"os"
	"os/signal"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"golang.org/x/sys/unix"

	"runner/internal/guest"
)

const smokeStreamSize = 30 << 20

func TestRealGuestStreaming(t *testing.T) {
	if os.Geteuid() != 0 {
		t.Skip("guest streaming smoke requires a privileged KVM host")
	}
	ctx, cancel := signal.NotifyContext(t.Context(), os.Interrupt, syscall.SIGTERM)
	defer cancel()
	delegated := smokeEnv(t, "JU_JAIL_BOOT_CGROUP_ROOT")
	base := smokeSpec(t)
	m := smokeManager(t, delegated, Capacity{MaxSandboxes: 2, CPUMillicores: 2000, HostMemoryBytes: 2 * sandboxHostMemory})
	a, b := base, base
	a.Profile = smokeAgentProfile(t)
	if !a.Profile.agentStreams {
		t.Fatal("streaming smoke requires a streaming-capable guest image")
	}
	a.RootFS = smokeEnv(t, "JU_JAIL_AGENT_ROOTFS")
	b = a
	a.ID, b.ID = "guest-stream-a", "guest-stream-b"
	first, second := bootAgent(t, ctx, m, delegated, a), bootAgent(t, ctx, m, delegated, b)
	const name = "input.bin"
	input, want := makeSmokeStreamInput(t, base.BaseDir)
	checkSmokeStreamRoundTrip(t, ctx, first, name, input, want, delegated, base.BaseDir, a.ID)
	if err := second.Download(ctx, name, io.Discard); !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("second sandbox could see first sandbox's file: %v", err)
	}
	checkSmokeStreamCancellation(t, ctx, first, name, want)
	checkSmokeStreamQuota(t, ctx, first, name, want)
	cleanupStarted := time.Now()
	oldAPI, oldGuest := generationEndpoints(t, a, a.ID)
	assertStopped(t, ctx, first)
	assertStopped(t, ctx, second)
	assertSmokeResourcesRemoved(t, delegated, a.BaseDir, a.ID)
	assertSmokeResourcesRemoved(t, delegated, b.BaseDir, b.ID)
	t.Logf("cleanup of both guests and reservations: %s", time.Since(cleanupStarted))
	reused, other := bootAgent(t, ctx, m, delegated, a), bootAgent(t, ctx, m, delegated, b)
	newAPI, newGuest := generationEndpoints(t, a, a.ID)
	assertOldEndpointsAbsent(t, oldAPI, oldGuest, newAPI, newGuest)
	if err := reused.Download(ctx, name, io.Discard); !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("reused ID inherited a file: %v", err)
	}
	assertStopped(t, ctx, reused)
	assertStopped(t, ctx, other)
	assertSmokeResourcesRemoved(t, delegated, a.BaseDir, a.ID)
	assertSmokeResourcesRemoved(t, delegated, b.BaseDir, b.ID)
	if err := checkArtifact(ctx, base.RootFS, io.Discard, base.Profile.rootFS); err != nil {
		t.Fatalf("base rootfs changed: %v", err)
	}
	if err := checkArtifact(ctx, a.RootFS, io.Discard, a.Profile.rootFS); err != nil {
		t.Fatalf("derived rootfs changed: %v", err)
	}
	t.Log("reaped both guests, reused both reservations, and verified both image digests")
}

func openSmokeStreamTemp(t *testing.T, dir string) *os.File {
	t.Helper()
	f, err := os.CreateTemp(dir, "transfer-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := errors.Join(f.Close(), os.Remove(f.Name())); err != nil {
			t.Error(err)
		}
	})
	return f
}

func makeSmokeStreamInput(t *testing.T, dir string) (*os.File, string) {
	t.Helper()
	f := openSmokeStreamTemp(t, dir)
	hash := sha256.New()
	const blockSize = 64 << 10
	var block [blockSize]byte
	output := io.MultiWriter(f, hash)
	for index := range smokeStreamSize / blockSize {
		for offset := range block {
			block[offset] = byte((index*31 + offset*17 + offset/256) & 0xff)
		}
		if _, err := output.Write(block[:]); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := f.Seek(0, io.SeekStart); err != nil {
		t.Fatal(err)
	}
	return f, hex.EncodeToString(hash.Sum(nil))
}

func checkSmokeStreamRoundTrip(t *testing.T, ctx context.Context, s *Sandbox, name string, input *os.File, want, delegated, dir, id string) {
	t.Helper()
	logSmokeStreamMemory(t, ctx, s, delegated, id, "before")
	started := time.Now()
	if err := s.Upload(ctx, name, input); err != nil {
		t.Fatal(err)
	}
	logSmokeTransferRate(t, "upload", started)
	logSmokeStreamMemory(t, ctx, s, delegated, id, "after upload")
	assertSmokeGuestDigest(t, ctx, s, name, want)
	got := sha256.New()
	out := openSmokeStreamTemp(t, dir)
	started = time.Now()
	if err := s.Download(ctx, name, io.MultiWriter(out, got)); err != nil {
		t.Fatal(err)
	}
	logSmokeTransferRate(t, "download", started)
	logSmokeStreamMemory(t, ctx, s, delegated, id, "after download")
	info, err := out.Stat()
	if err != nil || info.Size() != smokeStreamSize || hex.EncodeToString(got.Sum(nil)) != want {
		t.Fatalf("download had incorrect size or digest: %v", err)
	}
}

func assertSmokeGuestDigest(t *testing.T, ctx context.Context, s *Sandbox, name, want string) {
	t.Helper()
	res, err := s.Exec(ctx, Command{Path: "/usr/bin/sha256sum", Dir: WorkspaceDir, Args: []string{name}})
	got, _, hasField := strings.Cut(string(res.Stdout), " ")
	if err != nil || res.ExitCode != 0 || !hasField || got != want {
		t.Fatalf("guest SHA-256 mismatch: exit=%d %v", res.ExitCode, err)
	}
}

type cancelSmokeSource struct {
	cancel  context.CancelFunc
	started time.Time
}

func (r *cancelSmokeSource) Read(p []byte) (int, error) {
	if r.started.IsZero() {
		clear(p)
		r.started = time.Now()
		return len(p), nil
	}
	r.started = time.Now()
	r.cancel()
	return 0, context.Canceled
}

func checkSmokeStreamCancellation(t *testing.T, ctx context.Context, s *Sandbox, name, want string) {
	t.Helper()
	run, cancel := context.WithCancel(ctx)
	defer cancel()
	source := cancelSmokeSource{cancel: cancel}
	err := s.Upload(run, name, &source)
	if !errors.Is(err, context.Canceled) || errors.Is(err, ErrOutcomeUnknown) {
		t.Fatalf("interrupted upload: %v", err)
	}
	t.Logf("upload cancellation returned in %s", time.Since(source.started))
	assertSmokeGuestDigest(t, ctx, s, name, want)
}

func checkSmokeStreamQuota(t *testing.T, ctx context.Context, s *Sandbox, name, want string) {
	t.Helper()
	res, err := s.Exec(ctx, Command{Path: "/usr/bin/stat", Dir: WorkspaceDir, Args: []string{"-f", "-c", "%b %S %c", "."}})
	fields := strings.Fields(string(res.Stdout))
	if err != nil || res.ExitCode != 0 || len(fields) != 3 {
		t.Fatalf("inspect workspace quota: %v", err)
	}
	blocks, blocksErr := strconv.ParseUint(fields[0], 10, 64)
	size, sizeErr := strconv.ParseUint(fields[1], 10, 64)
	if errors.Join(blocksErr, sizeErr) != nil || blocks*size != guest.WorkspaceBytes || fields[2] != "4096" {
		t.Fatalf("workspace quota differs from %d bytes and 4096 inodes", guest.WorkspaceBytes)
	}
	// Capture stderr over Exec. The full workspace has no space left for a log file.
	fill, err := s.Exec(ctx, Command{
		Path: "/usr/bin/dd", Dir: WorkspaceDir,
		Args: []string{"if=/dev/zero", "of=quota-fill", "bs=1M", "count=97"},
	})
	if err != nil || fill.ExitCode != 1 || !strings.Contains(string(fill.Stderr), "No space left on device") {
		t.Fatalf("workload did not report ENOSPC: exit=%d, stderr=%q, error=%v", fill.ExitCode, fill.Stderr, err)
	}
	if err := s.Upload(ctx, name, strings.NewReader("would replace")); !errors.Is(err, ErrFileNoSpace) {
		t.Fatalf("full workspace upload: %v", err)
	}
	assertSmokeGuestDigest(t, ctx, s, name, want)
	runFileSmokeCommand(t, ctx, s, "/usr/bin/rm", "quota-fill")
	t.Logf("Exec and Upload both hit the %d MiB workspace quota", guest.WorkspaceBytes>>20)
}

func logSmokeTransferRate(t *testing.T, operation string, started time.Time) {
	t.Helper()
	elapsed := time.Since(started)
	t.Logf("%s: %d bytes in %s (%.2f MiB/s)", operation, smokeStreamSize, elapsed, float64(smokeStreamSize)/(1<<20)/elapsed.Seconds())
}

func logSmokeStreamMemory(t *testing.T, ctx context.Context, s *Sandbox, delegated, id, stage string) {
	t.Helper()
	unit, err := os.OpenRoot(delegated)
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		if err := unit.Close(); err != nil {
			t.Error(err)
		}
	}()
	vmm, vmmErr := unit.ReadFile(filepath.Join(id, "memory.peak"))
	total, totalErr := unit.ReadFile("memory.peak")
	var host unix.Rusage
	if err := errors.Join(vmmErr, totalErr, unix.Getrusage(unix.RUSAGE_SELF, &host)); err != nil {
		t.Fatal(err)
	}
	agent, err := s.Exec(ctx, Command{Path: "/bin/sh", Args: []string{"-c", `grep '^VmHWM:' "/proc/$PPID/status"`}})
	if err != nil || agent.ExitCode != 0 {
		t.Fatalf("read Guest Agent RSS peak: exit=%d %v", agent.ExitCode, err)
	}
	t.Logf("%s: VMM cgroup peak=%s bytes, Guest Agent %s, Runtime peak RSS=%d KiB, systemd unit cgroup peak=%s bytes",
		stage, strings.TrimSpace(string(vmm)), strings.Join(strings.Fields(string(agent.Stdout)), " "),
		host.Maxrss, strings.TrimSpace(string(total)))
}
