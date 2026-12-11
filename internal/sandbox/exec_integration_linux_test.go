//go:build first_boot_integration

package sandbox

import (
	"bytes"
	"context"
	"errors"
	"io"
	"os"
	"os/signal"
	"strings"
	"syscall"
	"testing"
	"time"
)

func TestRealGuestExec(t *testing.T) {
	if os.Geteuid() != 0 {
		t.Skip("guest execution smoke requires a privileged KVM host")
	}
	ctx, stop := signal.NotifyContext(t.Context(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	delegated := smokeEnv(t, "JU_JAIL_BOOT_CGROUP_ROOT")
	base := smokeSpec(t)
	manager := smokeManager(t, delegated, oneSandbox())
	spec := base
	spec.Profile = smokeAgentProfile(t)
	if !spec.Profile.agentExec {
		t.Fatal("smoke requires an image advertising Exec")
	}
	spec.RootFS = smokeEnv(t, "JU_JAIL_AGENT_ROOTFS")
	spec.ID = "guest-exec"
	s := bootAgent(t, ctx, manager, delegated, spec)

	checkRealCommandResults(t, ctx, s)
	checkRealCommandFailures(t, ctx, s)
	checkRealExecutionCleanup(t, ctx, s)

	shutdown := time.Now()
	assertStopped(t, ctx, s)
	t.Logf("guest shutdown and reap: %s", time.Since(shutdown))
	assertSmokeResourcesRemoved(t, delegated, spec.BaseDir, spec.ID)
	reused := bootAgent(t, ctx, manager, delegated, spec)
	assertStopped(t, ctx, reused)
	assertSmokeResourcesRemoved(t, delegated, spec.BaseDir, spec.ID)
	if err := checkArtifact(ctx, base.RootFS, io.Discard, base.Profile.rootFS); err != nil {
		t.Fatalf("base rootfs changed: %v", err)
	}
	t.Log("same ID and single reservation reused; host workspace, sockets and cgroup removed; base hash preserved")
}

func checkRealCommandResults(t *testing.T, ctx context.Context, s *Sandbox) {
	t.Helper()
	started := time.Now()
	result, err := s.Exec(ctx, Command{Path: "/bin/echo", Args: []string{"Hello from Ju-Jail"}})
	if err != nil || string(result.Stdout) != "Hello from Ju-Jail\n" || len(result.Stderr) != 0 || result.ExitCode != 0 {
		t.Fatalf("echo: %+v, %v", result, err)
	}
	t.Logf("echo execution and guest cleanup: %s", time.Since(started))

	result, err = s.Exec(ctx, Command{
		Path: "/bin/sh", Dir: "/tmp", Env: []EnvVar{{Name: "TERM", Value: "dumb"}},
		Args: []string{"-c", `set -eu
test "$(id -u)" = 61000
test "$(id -g)" = 61000
test "$(id -G)" = 61000
grep -Eq '^CapEff:[[:space:]]+0+$' /proc/self/status
grep -Eq '^NoNewPrivs:[[:space:]]+1$' /proc/self/status
group=$(sed -n 's/^0:://p' /proc/self/cgroup)
test "$group" = /system.slice/ju-jail-guest-agent.service/workload
test "$(cat /sys/fs/cgroup"$group"/pids.max)" = 16
test ! -w /sys/fs/cgroup"$group"/cgroup.procs
test ! -w /sys/fs/cgroup"${group%/*}"/cgroup.procs
test "${INVOCATION_ID-unset}" = unset
printf '%s\n' "$PWD" "$TERM" "$1" "$2" "$3"
printf 'diagnostic\n' >&2
exit 19`, "test", "two words", "$(literal)", ""},
	})
	if err != nil || string(result.Stdout) != "/tmp\ndumb\ntwo words\n$(literal)\n\n" ||
		string(result.Stderr) != "diagnostic\n" || result.ExitCode != 19 {
		t.Fatalf("command contract: %+v, %v", result, err)
	}
}

func checkRealCommandFailures(t *testing.T, ctx context.Context, s *Sandbox) {
	t.Helper()
	if result, err := s.Exec(ctx, Command{Path: "/ju-jail-missing-executable"}); !errors.Is(err, ErrExecutableNotFound) || result.ExitCode != -1 {
		t.Fatalf("missing executable: %+v, %v", result, err)
	}
	if result, err := s.Exec(ctx, Command{Path: "/bin/true", Dir: "/ju-jail-missing-dir"}); !errors.Is(err, ErrInvalidCommand) || result.ExitCode != -1 {
		t.Fatalf("invalid working directory: %+v, %v", result, err)
	}
	result, err := s.Exec(ctx, Command{Path: "/usr/bin/head", Args: []string{"-c", "65537", "/dev/zero"}})
	if !errors.Is(err, ErrOutputLimit) || result.ExitCode != -1 || len(result.Stdout) != 65536 ||
		len(result.Stderr) != 0 || len(bytes.Trim(result.Stdout, "\x00")) != 0 {
		t.Fatalf("output limit: stdout=%d stderr=%d exit=%d: %v", len(result.Stdout), len(result.Stderr), result.ExitCode, err)
	}
}

func checkRealExecutionCleanup(t *testing.T, ctx context.Context, s *Sandbox) {
	t.Helper()
	normal := detachedWorkload("normal", "")
	result, err := s.Exec(ctx, normal)
	if err != nil || result.ExitCode != 0 || string(result.Stdout) != "ready\n" {
		t.Fatalf("parent exit with detached descendant: %+v, %v", result, err)
	}
	assertGuestDescendantStopped(t, ctx, s, "normal")

	timeout := detachedWorkload("timeout", "hold")
	timeout.Timeout = 3 * time.Second
	started := time.Now()
	result, err = s.Exec(ctx, timeout)
	if !errors.Is(err, ErrCommandTimeout) || errors.Is(err, ErrOutcomeUnknown) ||
		result.ExitCode != -1 || string(result.Stdout) != "ready\n" {
		t.Fatalf("confirmed timeout: %+v, %v", result, err)
	}
	t.Logf("timeout and guest cleanup: %s", time.Since(started))
	assertGuestDescendantStopped(t, ctx, s, "timeout")

	canceled := detachedWorkload("cancel", "hold")
	cancelCtx, cancel := context.WithCancel(ctx)
	timer := time.AfterFunc(4*time.Second, cancel)
	defer cancel()
	defer timer.Stop()
	started = time.Now()
	result, err = s.Exec(cancelCtx, canceled)
	if !errors.Is(err, context.Canceled) || !errors.Is(err, ErrOutcomeUnknown) || result.ExitCode != -1 {
		t.Fatalf("canceled exchange: %+v, %v", result, err)
	}
	t.Logf("caller cancellation: %s", time.Since(started))
	assertGuestDescendantStopped(t, ctx, s, "cancel")
	t.Log("fresh cgroups created after normal exit, timeout and disconnect; detached descendants stopped")
}

func detachedWorkload(marker, hold string) Command {
	// PID publication through the FIFO proves setsid completed before the
	// parent exits. The child keeps both execution pipes open.
	return Command{Path: "/bin/sh", Args: []string{"-eu", "-c", `
fifo="/tmp/jj-ready-$1"
pidfile="/tmp/jj-pid-$1"
mkfifo "$fifo"
setsid /bin/sh -eu -c '  read -r pid comm state parent pgid sid rest < /proc/$$/stat
  test "$pgid" = "$$" && test "$sid" = "$$" || exit 8
  printf "ready\n"; printf "%s\n" "$$" > "$1"; exec sleep 25' marker "$fifo" &
read -r pid < "$fifo"
printf '%s\n' "$pid" > "$pidfile"
rm "$fifo"
if [ "$2" = hold ]; then exec sleep 25; fi
`, "fixture", marker, hold}}
}

func assertGuestDescendantStopped(t *testing.T, ctx context.Context, s *Sandbox, marker string) {
	t.Helper()
	result, err := s.Exec(ctx, Command{Path: "/bin/sh", Args: []string{"-eu", "-c", `
read -r pid < "/tmp/jj-pid-$1"
case "$pid" in ''|*[!0-9]*) exit 9;; esac
if [ -e "/proc/$pid/stat" ]; then
  # PID 1 reaps an orphan asynchronously after cgroup.events reports empty.
  # A zombie is already dead. The recorded child's comm is "sleep".
  state=$(awk '{print $3}' "/proc/$pid/stat") || test ! -e "/proc/$pid/stat"
  test "${state:-Z}" = Z
fi
printf 'gone\n'
`, "fixture", marker}})
	if err != nil || strings.TrimSpace(string(result.Stdout)) != "gone" || result.ExitCode != 0 {
		t.Fatalf("descendant %s survived or was never created: %+v, %v", marker, result, err)
	}
}
