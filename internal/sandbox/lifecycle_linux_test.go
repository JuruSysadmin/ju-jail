package sandbox

import (
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"runner/internal/firecracker"
	"runner/internal/jailer"
)

type scriptedAPI struct {
	calls  []string
	failAt string
}

func (a *scriptedAPI) visit(step string) error {
	a.calls = append(a.calls, step)
	if a.failAt == step {
		return firecracker.ErrOutcomeUnknown
	}
	return nil
}

func (a *scriptedAPI) ConfigureMachine(_ context.Context, m firecracker.MachineConfig) error {
	if m.VCPUCount != 1 || m.MemSizeMiB != 256 {
		return fmt.Errorf("machine: %+v", m)
	}
	return a.visit("machine")
}

func (a *scriptedAPI) ConfigureBootSource(_ context.Context, s firecracker.BootSource) error {
	if s.KernelImagePath != "/vmlinux" || s.BootArgs == nil || !strings.Contains(*s.BootArgs, "console=ttyS0") {
		return fmt.Errorf("source: %+v", s)
	}
	return a.visit("kernel")
}

func (a *scriptedAPI) ConfigureDrive(_ context.Context, d firecracker.Drive) error {
	if !d.IsRootDevice || d.PathOnHost == nil || *d.PathOnHost != "/rootfs.ext4" {
		return fmt.Errorf("drive: %+v", d)
	}
	return a.visit("disk")
}

func (a *scriptedAPI) ConfigureNetwork(_ context.Context, n firecracker.NetworkInterface) error {
	if n.ID != "eth0" || n.HostDev == "" || n.GuestMAC == "" {
		return fmt.Errorf("network: %+v", n)
	}
	return a.visit("network")
}

func (a *scriptedAPI) ConfigureVsock(_ context.Context, cfg firecracker.VsockConfig) error {
	if cfg.GuestCID != 3 || cfg.UDSPath != "/v0000001" {
		return fmt.Errorf("vsock: %+v", cfg)
	}
	return a.visit("vsock")
}
func (a *scriptedAPI) StartInstance(context.Context) error { return a.visit("start") }
func (a *scriptedAPI) DescribeInstance(context.Context) (firecracker.InstanceInfo, error) {
	return firecracker.InstanceInfo{ID: "guest", State: firecracker.InstanceRunning}, a.visit("describe")
}

func TestProvisionOrderAndNoMutationReplay(t *testing.T) {
	order := []string{"machine", "kernel", "disk", "start", "describe"}
	for _, failAt := range append(slices.Clone(order), "success") {
		t.Run(failAt, func(t *testing.T) {
			api := &scriptedAPI{failAt: failAt}
			spec := Spec{ID: "guest", Profile: Profile{cpus: 1, memory: 256}}
			_, err := provision(t.Context(), api, spec, "v0000001", &console{}, &Evidence{})
			index := slices.Index(order, failAt)
			if index < 0 {
				if err != nil || !slices.Equal(api.calls, order) {
					t.Fatalf("success: %v, %v", api.calls, err)
				}
				return
			}
			if !errors.Is(err, firecracker.ErrOutcomeUnknown) || !slices.Equal(api.calls, order[:index+1]) {
				t.Fatalf("step %s was repeated or bypassed: %v, %v", failAt, api.calls, err)
			}
		})
	}
}

func TestProvisionConfiguresVsockBeforeStart(t *testing.T) {
	order := []string{"machine", "kernel", "disk", "vsock", "start", "describe"}
	spec := Spec{ID: "guest", Profile: Profile{cpus: 1, memory: 256, agent: true}}
	api := &scriptedAPI{}
	if _, err := provision(t.Context(), api, spec, "v0000001", &console{}, &Evidence{}); err != nil || !slices.Equal(api.calls, order) {
		t.Fatalf("vsock order: %v, %v", api.calls, err)
	}
	api = &scriptedAPI{failAt: "vsock"}
	if _, err := provision(t.Context(), api, spec, "v0000001", &console{}, &Evidence{}); !errors.Is(err, firecracker.ErrOutcomeUnknown) || !slices.Equal(api.calls, order[:4]) {
		t.Fatalf("uncertain vsock mutation allowed boot or replay: %v, %v", api.calls, err)
	}
}

type recoveringProcess struct {
	done    chan struct{}
	attempt atomic.Int32
}

func (p *recoveringProcess) Done() <-chan struct{} { return p.done }
func (p *recoveringProcess) Wait(ctx context.Context) (jailer.Exit, error) {
	<-ctx.Done()
	return jailer.Exit{}, ctx.Err()
}

func (p *recoveringProcess) Stop(ctx context.Context) (jailer.Exit, error) {
	if err := ctx.Err(); err != nil {
		return jailer.Exit{}, err
	}
	if p.attempt.Add(1) == 1 {
		return jailer.Exit{Exited: true}, os.ErrPermission
	}
	return jailer.Exit{Exited: true, ResourcesReleased: true}, nil
}

func TestRollbackRetainsOwnershipAndErrors(t *testing.T) {
	p := &recoveringProcess{done: make(chan struct{})}
	s := &Sandbox{process: p, stopGate: make(chan struct{}, 1), shutdownTimeout: time.Second}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	handle, _, err := s.rollback(ctx, Evidence{}, firecracker.ErrOutcomeUnknown)
	if handle != s || !errors.Is(err, os.ErrPermission) || !errors.Is(err, firecracker.ErrOutcomeUnknown) {
		t.Fatalf("lost rollback evidence: %p %v", handle, err)
	}
	results := make(chan error, 2)
	for range 2 {
		go func() {
			exit, err := handle.Stop(t.Context())
			if !exit.Released {
				err = errors.Join(err, errors.New("cleanup still pending"))
			}
			results <- err
		}()
	}
	for range 2 {
		if err := <-results; err != nil {
			t.Fatal(err)
		}
	}
}

func TestConsoleEvidence(t *testing.T) {
	c := &console{observed: make(chan time.Time, 1)}
	feed := func(text string) {
		t.Helper()
		if _, err := c.Write([]byte(text)); err != nil {
			t.Fatal(err)
		}
	}
	feed("[  OK  ] " + statusLine + "\n") // before InstanceStart
	c.armed.Store(true)
	feed("[   0.100000] " + statusLine + "\n")
	feed(strings.Repeat("x", len(c.line)+1) + "[  OK  ] " + statusLine + "\n")
	if len(c.observed) != 0 {
		t.Fatal("accepted stale, kernel, or overlong evidence")
	}
	since := time.Now()
	feed("\r[  OK  ] Reached target ")
	feed("multi-user.target - Multi-User System.\r\n")
	ctx, cancel := context.WithTimeout(t.Context(), time.Second)
	defer cancel()
	if elapsed, err := awaitUserspace(ctx, c.observed, nil, since); err != nil || elapsed < 0 {
		t.Fatalf("missing serial evidence: %v %v", elapsed, err)
	}
}

func TestUserspaceExitAndTimeout(t *testing.T) {
	exited := make(chan struct{})
	close(exited)
	if _, err := awaitUserspace(t.Context(), nil, exited, time.Now()); err == nil {
		t.Fatal("expected unexpected exit")
	}
	expired, cancel := context.WithDeadline(t.Context(), time.Now().Add(-time.Second))
	defer cancel()
	if _, err := awaitUserspace(expired, nil, nil, time.Now()); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("expected boot deadline: %v", err)
	}
}

func TestCopyArtifactIsolationAndHash(t *testing.T) {
	data := []byte("base image")
	src := filepath.Join(t.TempDir(), "base")
	if err := os.WriteFile(src, data, 0o600); err != nil {
		t.Fatal(err)
	}
	root, err := os.OpenRoot(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := root.Close(); err != nil {
			t.Error(err)
		}
	})
	want := digest{Size: int64(len(data)), SHA256: fmt.Sprintf("%x", sha256.Sum256(data))}
	if err := copyArtifact(t.Context(), root, src, diskName, want, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := root.WriteFile(diskName, []byte("guest changed copy"), 0o600); err != nil {
		t.Fatal(err)
	}
	b, err := os.ReadFile(src) // #nosec G304 -- src is a file created in this test's private directory.
	if err != nil || string(b) != string(data) {
		t.Fatalf("base changed: %v", err)
	}
	want.SHA256 = strings.Repeat("0", 64)
	if err := copyArtifact(t.Context(), root, src, "bad", want, 0o600); err == nil {
		t.Fatal("accepted mismatched bytes")
	}
}
