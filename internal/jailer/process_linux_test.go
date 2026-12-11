package jailer

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/http"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"testing"
	"time"
)

// The test executable doubles as a foreground process that accepts jailer argv.
func TestMain(m *testing.M) {
	if len(os.Args) > 1 && os.Args[1] == "--id" {
		os.Exit(helper(os.Args[1:]))
	}
	os.Exit(m.Run())
}

func helper(args []string) int {
	if len(args) != 15 {
		return 80
	}
	id := args[1]
	if !slices.Equal(args, []string{"--id", id, "--exec-file", args[3], "--uid", "65534", "--gid", "65534", "--chroot-base-dir", args[9], "--cgroup-version", "2", "--", "--api-sock", args[14]}) || !strings.HasPrefix(args[14], "/") || len(args[14]) != 9 {
		return 81
	}
	if id == "early" {
		return 23
	}
	term := make(chan os.Signal, 1)
	signal.Notify(term, syscall.SIGTERM)
	defer signal.Stop(term)
	if !validID.MatchString(id) || args[9] != filepath.Join(os.Getenv("JU_TEST_BASE"), id) {
		return 81
	}
	private, err := os.OpenRoot(args[9])
	if err != nil {
		return 82
	}
	relative := filepath.Join(filepath.Base(args[3]), id, "root")
	root := filepath.Join(args[9], relative)
	if err := errors.Join(private.MkdirAll(relative, 0o700), private.Close()); err != nil {
		return 82
	}
	if id == "cancel" {
		conn, err := net.DialUnix("unixgram", nil, &net.UnixAddr{Name: filepath.Join(os.Getenv("JU_TEST_BASE"), "notify"), Net: "unixgram"})
		if err != nil {
			return 83
		}
		_, err = conn.Write([]byte{1})
		if errors.Join(err, conn.Close()) != nil {
			return 84
		}
	}
	if id == "timeout" || id == "cancel" {
		<-term
		return 0
	}
	return helperAPI(id, root, args[14][1:], term)
}

func helperAPI(id, root, socket string, term <-chan os.Signal) int {
	ln, err := net.ListenUnix("unix", &net.UnixAddr{Name: filepath.Join(root, socket), Net: "unix"})
	if err != nil {
		return 85
	}
	srv := &http.Server{ReadHeaderTimeout: time.Second, Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != "GET" || r.URL.Path != "/version" {
			http.Error(w, "unexpected", 400)
			return
		}
		version := "1.17.0"
		if id == "wrong" {
			version = "1.16.0"
		}
		if _, err := fmt.Fprintf(w, `{"firecracker_version":%q}`, version); err != nil {
			return
		}
	})}
	done := make(chan error, 1)
	go func() { done <- srv.Serve(ln) }()
	for range term {
		if id != "force" {
			break
		}
	}
	if err := srv.Close(); err != nil {
		return 86
	}
	if !errors.Is(<-done, http.ErrServerClosed) {
		return 87
	}
	return 0
}

func fixture(t *testing.T, id string) Config {
	t.Helper()
	dir, err := os.MkdirTemp("/tmp", "jj-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := os.RemoveAll(dir); err != nil {
			t.Error(err)
		}
	})
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv("JU_TEST_BASE", dir)
	t.Setenv("GORACE", "atexit_sleep_ms=0")
	return Config{
		ID:              id,
		BaseDir:         dir,
		JailerPath:      exe,
		FirecrackerPath: "/usr/bin/true",
		UID:             65534,
		GID:             65534,
		StartupTimeout:  5 * time.Second,
		ShutdownTimeout: time.Second,
	}
}

func absent(t *testing.T, c Config) {
	t.Helper()
	if _, err := os.Lstat(filepath.Join(c.BaseDir, c.ID)); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("workspace cleanup: %v", err)
	}
}

func TestConcurrentStop(t *testing.T) {
	c := fixture(t, "normal")
	ctx, cancel := context.WithCancel(t.Context())
	p, err := Start(ctx, c)
	cancel()
	if err != nil {
		t.Fatal(err)
	}
	if _, err := Start(t.Context(), c); !errors.Is(err, os.ErrExist) {
		t.Fatalf("duplicate workspace: %v", err)
	}
	results := make(chan error, 8)
	for range 8 {
		go func() {
			exit, err := p.Stop(t.Context())
			if err == nil && (exit.Code != 0 || exit.Forced || !exit.Requested) {
				err = fmt.Errorf("unexpected exit %+v", exit)
			}
			results <- err
		}()
	}
	for range 8 {
		if err := <-results; err != nil {
			t.Fatal(err)
		}
	}
	if err := p.child.Signal(syscall.Signal(0)); !errors.Is(err, os.ErrProcessDone) {
		t.Fatalf("not reaped: %v", err)
	}
	absent(t, c)
}

func TestForce(t *testing.T) {
	c := fixture(t, "force")
	c.ShutdownTimeout = 50 * time.Millisecond
	p, err := Start(t.Context(), c)
	if err != nil {
		t.Fatal(err)
	}
	exit, err := p.Stop(t.Context())
	var signalExit *exec.ExitError
	if err != nil || !exit.Forced || !errors.As(exit.WaitErr, &signalExit) {
		t.Fatalf("forced exit %+v, %v", exit, err)
	}
	absent(t, c)
}

func TestUnexpectedExit(t *testing.T) {
	c := fixture(t, "dies")
	p, err := Start(t.Context(), c)
	if err != nil {
		t.Fatal(err)
	}
	if err := p.child.Kill(); err != nil {
		t.Fatal(err)
	}
	_, err = p.Wait(t.Context())
	if !errors.Is(err, ErrUnexpectedExit) {
		t.Fatalf("unexpected exit lost: %v", err)
	}
	absent(t, c)
}

func failedStart(t *testing.T, c Config) error {
	t.Helper()
	_, err := Start(t.Context(), c)
	if err == nil {
		t.Fatal("unexpected startup success")
	}
	absent(t, c)
	return err
}

func TestFailedPreparationRemovesWorkspaceBeforeExec(t *testing.T) {
	c := fixture(t, "normal")
	failure := errors.New("second artifact failed validation")
	c.PrepareGuest = func(_ context.Context, root *os.Root) error {
		if err := root.WriteFile("first-artifact", []byte("staged"), 0o600); err != nil {
			return err
		}
		return failure
	}
	p, err := Start(t.Context(), c)
	if p != nil || !errors.Is(err, failure) {
		t.Fatalf("partial provision returned %v, %v", p, err)
	}
	absent(t, c)
}

func TestRollback(t *testing.T) {
	c := fixture(t, "early")
	err := failedStart(t, c)
	var exit *exec.ExitError
	if !errors.As(err, &exit) || exit.ExitCode() != 23 || !errors.Is(err, ErrUnexpectedExit) {
		t.Fatal(err)
	}
	c.ID = "wrong"
	if err := failedStart(t, c); !errors.Is(err, ErrIncompatibleVersion) {
		t.Fatal(err)
	}
	c.ID = "timeout"
	c.StartupTimeout = 200 * time.Millisecond
	if err := failedStart(t, c); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatal(err)
	}
}

func TestExecutableFailure(t *testing.T) {
	c := fixture(t, "exec")
	c.JailerPath = filepath.Join(c.BaseDir, "missing")
	if err := failedStart(t, c); !errors.Is(err, os.ErrNotExist) {
		t.Fatal(err)
	}
	if err := os.WriteFile(c.JailerPath, []byte("invalid"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(c.JailerPath, 0o700); err != nil { // #nosec G302 -- private fixture requires execute permission to reach ENOEXEC.
		t.Fatal(err)
	}
	if err := failedStart(t, c); !errors.Is(err, syscall.ENOEXEC) {
		t.Fatal(err)
	}
}

func TestStartupCancellation(t *testing.T) {
	c := fixture(t, "cancel")
	ln, err := (&net.ListenConfig{}).ListenPacket(t.Context(), "unixgram", filepath.Join(c.BaseDir, "notify"))
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		if err := ln.Close(); err != nil {
			t.Error(err)
		}
	}()
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	done := make(chan error, 1)
	go func() { _, err := Start(ctx, c); done <- err }()
	if err := ln.SetReadDeadline(time.Now().Add(c.StartupTimeout)); err != nil {
		t.Fatal(err)
	}
	var b [1]byte
	if _, _, err := ln.ReadFrom(b[:]); err != nil {
		t.Fatal(err)
	}
	cancel()
	if err := <-done; !errors.Is(err, context.Canceled) {
		t.Fatal(err)
	}
	absent(t, c)
}

func TestWorkspaceBoundaries(t *testing.T) {
	c := fixture(t, "valid")
	for _, id := range []string{"..", "../other", "a/b", ""} {
		bad := c
		bad.ID = id
		if err := bad.validate(); err == nil {
			t.Errorf("accepted %q", id)
		}
	}
	link := filepath.Join(c.BaseDir, "link")
	if err := os.Symlink(c.BaseDir, link); err != nil {
		t.Fatal(err)
	}
	bad := c
	bad.BaseDir = link
	if err := bad.validate(); err == nil {
		t.Fatal("accepted symlink base")
	}
}

func TestWorkspaceCleanupIdentity(t *testing.T) {
	c := fixture(t, "valid")
	link := filepath.Join(c.BaseDir, "link")
	if err := os.Symlink(c.BaseDir, link); err != nil {
		t.Fatal(err)
	}
	w, err := reserve(c)
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		if err := w.base.Close(); err != nil {
			t.Error(err)
		}
	}()
	if err := os.Rename(filepath.Join(c.BaseDir, c.ID), filepath.Join(c.BaseDir, "original")); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(link, filepath.Join(c.BaseDir, c.ID)); err != nil {
		t.Fatal(err)
	}
	if err := w.cleanup(); err == nil {
		t.Fatal("accepted replaced workspace")
	}
	if err := os.Remove(filepath.Join(c.BaseDir, c.ID)); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(filepath.Join(c.BaseDir, "original"), filepath.Join(c.BaseDir, c.ID)); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(link, filepath.Join(c.BaseDir, c.ID, "external")); err != nil {
		t.Fatal(err)
	}
	for range 2 {
		if err := w.cleanup(); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := os.Lstat(link); err != nil {
		t.Fatal(err)
	}
}
