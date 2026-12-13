//go:build first_boot_integration

package localapi

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"
)

func TestRealLocalAPIRecovery(t *testing.T) {
	if os.Geteuid() != 0 || os.Getenv("JU_JAIL_API_SMOKE") != "1" {
		t.Skip("requires the privileged, network-isolated API smoke harness")
	}
	ctx, cancel := context.WithTimeout(t.Context(), 4*time.Minute)
	defer cancel()
	cfg := smokeConfig(t)
	cfg.MaxSandboxes = 1
	first := startRecoverySupervisor(t, ctx, cfg)
	host := startSmokeFrontend(t, ctx, cfg)
	client := &http.Client{Timeout: 120 * time.Second}
	address := createRealSandbox(t, ctx, client, host, "before-crash", 90)
	_, id, _ := strings.Cut(address, "/v1/sandboxes/")
	if err := first.Process.Kill(); err != nil {
		t.Fatal(err)
	}
	if err := first.Wait(); first.ProcessState == nil || first.ProcessState.Success() {
		t.Fatalf("expected abrupt supervisor exit, got %v", err)
	}
	group := filepath.Join(cfg.Cgroup, id)
	events, err := os.ReadFile(filepath.Join(group, "cgroup.events"))
	if err != nil || !strings.Contains(string(events), "populated 1\n") {
		t.Fatalf("expected an orphan in the old cgroup: %s: %v", events, err)
	}

	second := startRecoverySupervisor(t, ctx, cfg)
	smokeStatus(t, ctx, client, "GET", host+"/readyz", http.StatusNoContent)
	stopRealSandbox(t, ctx, client, address, cfg)
	replacement := createRealSandbox(t, ctx, client, host, "after-crash", 60)
	stopRealSandbox(t, ctx, client, replacement, cfg)
	if err := errors.Join(second.Process.Signal(syscall.SIGTERM), second.Wait()); err != nil {
		t.Fatalf("recovered supervisor shutdown: %v", err)
	}
}

func startRecoverySupervisor(t *testing.T, ctx context.Context, cfg SupervisorConfig) *exec.Cmd {
	t.Helper()
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	config, err := json.Marshal(cfg)
	if err != nil {
		t.Fatal(err)
	}
	cmd := exec.CommandContext(ctx, self, "-test.run=^TestRecoverySupervisorChild$")
	cmd.Env = []string{"JU_JAIL_RECOVERY_SUPERVISOR=" + string(config)}
	cmd.Stderr = os.Stderr
	out, err := cmd.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if cmd.ProcessState == nil {
			_ = cmd.Process.Kill()
			_ = cmd.Wait()
		}
	})
	if line, err := bufio.NewReader(out).ReadString('\n'); line != "ready\n" || err != nil {
		t.Fatalf("supervisor readiness: %q: %v", line, err)
	}
	return cmd
}

func TestRecoverySupervisorChild(t *testing.T) {
	config := os.Getenv("JU_JAIL_RECOVERY_SUPERVISOR")
	if config == "" {
		t.Skip("supervisor child fixture")
	}
	var cfg SupervisorConfig
	if err := json.Unmarshal([]byte(config), &cfg); err != nil {
		t.Fatal(err)
	}
	ctx, stop := signal.NotifyContext(t.Context(), syscall.SIGTERM)
	defer stop()
	logger := slog.New(slog.NewTextHandler(os.Stderr, nil))
	err := serveSupervisor(ctx, cfg, logger, func() {
		if _, err := fmt.Fprintln(os.Stdout, "ready"); err != nil {
			t.Error(err)
			stop()
		}
	})
	if err != nil {
		t.Fatal(err)
	}
}
