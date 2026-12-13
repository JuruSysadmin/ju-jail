//go:build first_boot_integration

package localapi

import (
	"bufio"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"runner/internal/access"
	"runner/internal/sandbox"
)

func TestRealLocalAPI(t *testing.T) {
	if sdk := os.Getenv("JU_JAIL_SDK_SMOKE"); sdk != "" {
		runRealLocalAPI(t, 1, func(t *testing.T, ctx context.Context, host string, cfg SupervisorConfig) {
			runSDKSmoke(t, ctx, host, cfg, sdk)
		})
		return
	}
	runRealLocalAPI(t, 2, runAPISmoke)
}

func TestRealLocalAPILoad(t *testing.T) {
	runRealLocalAPI(t, 2, runAPILoadSmoke)
}

func runRealLocalAPI(t *testing.T, maxSandboxes int, smoke func(*testing.T, context.Context, string, SupervisorConfig)) {
	t.Helper()
	if os.Geteuid() != 0 || os.Getenv("JU_JAIL_API_SMOKE") != "1" {
		t.Skip("requires the privileged, network-isolated API smoke harness")
	}
	ctx, stop := signal.NotifyContext(t.Context(), os.Interrupt, syscall.SIGTERM)
	t.Cleanup(stop)
	cfg := smokeConfig(t)
	cfg.MaxSandboxes = maxSandboxes
	run, cancel := context.WithCancel(ctx)
	ready, serveDone := make(chan struct{}), make(chan error, 1)
	logger := slog.New(slog.NewTextHandler(os.Stderr, nil))
	go func() {
		serveDone <- serveSupervisor(run, cfg, logger, func() { close(ready) })
	}()
	defer func() {
		cancel()
		if err := <-serveDone; err != nil {
			t.Errorf("supervisor shutdown: %v", err)
		}
	}()
	select {
	case <-ready:
	case err := <-serveDone:
		serveDone <- err
		t.Fatalf("start supervisor: %v", err)
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}
	host := startSmokeFrontend(t, ctx, cfg)
	smoke(t, ctx, host, cfg)
}

func runSDKSmoke(t *testing.T, ctx context.Context, host string, cfg SupervisorConfig, script string) {
	t.Helper()
	node := os.Getenv("JU_JAIL_SDK_NODE")
	if !filepath.IsAbs(node) || !filepath.IsAbs(script) {
		t.Fatal("SDK smoke requires absolute Node and script paths")
	}
	cmd := exec.CommandContext(ctx, node, script, host)
	cmd.Env = []string{"PATH=/usr/bin:/bin"}
	cmd.SysProcAttr = &syscall.SysProcAttr{Credential: &syscall.Credential{
		Uid: cfg.FrontendUID, Gid: cfg.FrontendGID, Groups: []uint32{},
	}}
	cmd.Stdout, cmd.Stderr = os.Stdout, os.Stderr
	if err := cmd.Run(); err != nil {
		t.Fatalf("SDK smoke: %v", err)
	}
	for _, dir := range []string{cfg.Cgroup, cfg.Workspace} {
		entries, err := os.ReadDir(dir)
		if err != nil {
			t.Fatal(err)
		}
		for _, entry := range entries {
			if entry.IsDir() && entry.Name() != "runner" && entry.Name() != stateDirectory &&
				entry.Name() != ".socket-generation" {
				t.Errorf("SDK smoke left directory %s", filepath.Join(dir, entry.Name()))
			}
		}
	}
	t.Log("SDK smoke completed and left no sandbox cgroups or workspaces")
}

func smokeConfig(t *testing.T) SupervisorConfig {
	t.Helper()
	path, err := os.MkdirTemp("/run", "jj-http-")
	if err != nil {
		t.Fatal(err)
	}
	workspace, err := os.MkdirTemp("/var/lib", "jja-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := os.RemoveAll(path); err != nil {
			t.Error(err)
		}
		removeSmokeWorkspace(t, workspace)
	})
	if err := os.Chmod(path, 0o755); err != nil {
		t.Fatal(err)
	}
	manifest := filepath.Join(path, "manifest.json")
	copySmokeFile(t, os.Getenv("JU_JAIL_AGENT_MANIFEST"), manifest, 0o600)
	return SupervisorConfig{
		AuthMode: access.ModeLocal,
		Cgroup:   os.Getenv("JU_JAIL_BOOT_CGROUP_ROOT"), Workspace: workspace,
		Socket: filepath.Join(path, "api.sock"),
		Templates: []TemplateConfig{{
			ID: "base", Manifest: manifest,
			Kernel: os.Getenv("JU_JAIL_BOOT_KERNEL"), RootFS: os.Getenv("JU_JAIL_AGENT_ROOTFS"),
			VCPUCount: 1, MemoryMiB: 256, MaxVCPUCount: 1, MaxMemoryMiB: 256,
		}},
		Firecracker: os.Getenv("JU_JAIL_SMOKE_FIRECRACKER"), Jailer: os.Getenv("JU_JAIL_SMOKE_JAILER"),
		GuestUID: smokeUID(t, "JU_JAIL_SMOKE_UID"), GuestGID: smokeUID(t, "JU_JAIL_SMOKE_GID"),
		FrontendUID: smokeUID(t, "JU_JAIL_API_UID"), FrontendGID: smokeUID(t, "JU_JAIL_API_GID"),
		MaxSandboxes: 2, DefaultTTL: 60, MaxTTL: 90,
	}
}

func removeSmokeWorkspace(t *testing.T, path string) {
	t.Helper()
	entries, err := os.ReadDir(path)
	if err != nil {
		t.Error(err)
		return
	}
	for _, entry := range entries {
		if entry.Name() != stateDirectory && entry.Name() != ".socket-generation" {
			t.Errorf("preserving workspace %s for cleanup inspection", path)
			return
		}
	}
	if err := os.RemoveAll(path); err != nil {
		t.Error(err)
	}
}

func smokeUID(t *testing.T, name string) uint32 {
	t.Helper()
	id, err := strconv.ParseUint(os.Getenv(name), 10, 32)
	if err != nil || id == 0 {
		t.Fatalf("missing non-root smoke identity %s", name)
	}
	return uint32(id)
}

func copySmokeFile(t *testing.T, source, path string, mode os.FileMode) {
	t.Helper()
	in, err := os.Open(source)
	if err != nil {
		t.Fatal(err)
	}
	out, err := os.OpenFile(path, os.O_CREATE|os.O_EXCL|os.O_WRONLY, mode)
	if err != nil {
		t.Fatal(errors.Join(err, in.Close()))
	}
	_, err = io.Copy(out, in)
	if err := errors.Join(err, out.Close(), in.Close()); err != nil {
		t.Fatal(err)
	}
}

func startSmokeFrontend(t *testing.T, ctx context.Context, cfg SupervisorConfig) string {
	t.Helper()
	dir, err := os.MkdirTemp("/var/lib", "jj-http-bin-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := os.RemoveAll(dir); err != nil {
			t.Error(err)
		}
	})
	if err := os.Chmod(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	binary := filepath.Join(dir, "frontend.test")
	copySmokeFile(t, self, binary, 0o555)
	// testing cancels t.Context before running cleanup callbacks. Keep the
	// child alive until its owner sends SIGTERM and observes its exit.
	child, cancel := context.WithCancel(context.WithoutCancel(ctx))
	t.Cleanup(cancel)
	cmd := exec.CommandContext(child, binary, "-test.run=^TestLocalAPISmokeFrontend$")
	cmd.Env = []string{"JU_JAIL_API_CHILD_SOCKET=" + cfg.Socket}
	cmd.Stderr = os.Stderr
	cmd.SysProcAttr = &syscall.SysProcAttr{Credential: &syscall.Credential{
		Uid: cfg.FrontendUID, Gid: cfg.FrontendGID, Groups: []uint32{},
	}}
	out, err := cmd.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	host := make(chan string, 1)
	done := make(chan error, 1)
	go func() {
		reader := bufio.NewReader(out)
		url, err := reader.ReadString('\n')
		host <- strings.TrimSpace(url)
		_, readErr := io.Copy(io.Discard, reader)
		done <- errors.Join(err, readErr, cmd.Wait())
	}()
	t.Cleanup(func() {
		signalErr := cmd.Process.Signal(syscall.SIGTERM)
		if errors.Is(signalErr, os.ErrProcessDone) {
			signalErr = nil
		}
		watchdog := time.NewTimer(10 * time.Second)
		defer watchdog.Stop()
		var waitErr error
		select {
		case waitErr = <-done:
		case <-watchdog.C:
			cancel()
			waitErr = errors.Join(context.DeadlineExceeded, <-done)
		}
		if err := errors.Join(signalErr, waitErr); err != nil {
			t.Errorf("frontend shutdown: %v", err)
		}
	})
	select {
	case url := <-host:
		if !strings.HasPrefix(url, "http://127.0.0.1:") {
			t.Fatal("unprivileged frontend did not start")
		}
		return url
	case <-ctx.Done():
		t.Fatal(ctx.Err())
		return ""
	}
}

func TestLocalAPISmokeFrontend(t *testing.T) {
	socket := os.Getenv("JU_JAIL_API_CHILD_SOCKET")
	if socket == "" {
		t.Skip("frontend child fixture")
	}
	ctx, stop := signal.NotifyContext(t.Context(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	if l, err := listenFrontend(ctx, "0.0.0.0:0", socket); err == nil {
		t.Fatalf("frontend accepted external listener: %v", l.Close())
	}
	l, err := listenFrontend(ctx, "127.0.0.1:0", socket)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := io.WriteString(os.Stdout, "http://"+l.Addr().String()+"\n"); err != nil {
		t.Fatal(errors.Join(err, l.Close()))
	}
	logger := slog.New(slog.NewTextHandler(os.Stderr, nil))
	if err := serveHTTP(ctx, l, frontendProxyWithAuth(l.Addr().String(), newPeerTransport(socket, 0), access.ModeLocal, nil, logger), func() {}, logger, nil); err != nil {
		t.Fatal(err)
	}
}

func runAPISmoke(t *testing.T, ctx context.Context, host string, cfg SupervisorConfig) {
	t.Helper()
	client := &http.Client{Timeout: 120 * time.Second}
	smokeStatus(t, ctx, client, "GET", host+"/healthz", 204)
	smokeStatus(t, ctx, client, "GET", host+"/readyz", 204)
	first := createRealSandbox(t, ctx, client, host, "first", 60)
	second := createRealSandbox(t, ctx, client, host, "second", 60)
	payload := bytes.Repeat([]byte{0, 125, 177, 92, 5, 255}, (30<<20)/6)
	name := "/files/stream?path=proof.bin"
	smokeTransfer(t, ctx, client, first+name, payload)
	smokeStatus(t, ctx, client, "GET", second+name, 404)
	smokeReadDigest(t, ctx, client, first, payload)
	checkRealCancel(t, ctx, client, second+name)
	stopRealSandbox(t, ctx, client, first, cfg)
	stopRealSandbox(t, ctx, client, second, cfg)
	expiring := createRealSandbox(t, ctx, client, host, "expires", 8)
	checkRealTTL(t, ctx, client, expiring)
	stopRealSandbox(t, ctx, client, expiring, cfg)
	replacement := createRealSandbox(t, ctx, client, host, "replacement", 60)
	smokeStatus(t, ctx, client, "GET", replacement+name, 404)
	stopRealSandbox(t, ctx, client, replacement, cfg)
	t.Log("unprivileged frontend, loopback enforcement, stream integrity, isolation, TTL, cancellation and release verified")
}

func createRealSandbox(t *testing.T, ctx context.Context, client *http.Client, host, key string, ttl int) string {
	t.Helper()
	body := fmt.Sprintf(`{"template_id":"base","ttl_seconds":%d}`, ttl)
	res := request(t, ctx, client, "POST", host+"/v1/sandboxes", "application/json", key, strings.NewReader(body))
	defer closeSmokeResponse(t, res)
	if res.StatusCode != http.StatusCreated {
		t.Fatalf("create sandbox: %d", res.StatusCode)
	}
	return host + res.Header.Get("Location")
}

func smokeStatus(t *testing.T, ctx context.Context, client *http.Client, method, url string, want int) {
	t.Helper()
	res := request(t, ctx, client, method, url, "", "", nil)
	defer closeSmokeResponse(t, res)
	if res.StatusCode != want {
		t.Fatalf("%s: expected HTTP %d, got %d", method, want, res.StatusCode)
	}
}

func stopRealSandbox(t *testing.T, ctx context.Context, client *http.Client, address string, cfg SupervisorConfig) {
	t.Helper()
	smokeStatus(t, ctx, client, "DELETE", address, 204)
	id := address[strings.LastIndexByte(address, '/')+1:]
	for _, path := range []string{filepath.Join(cfg.Cgroup, id), filepath.Join(cfg.Workspace, id)} {
		if _, err := os.Stat(path); !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("sandbox cleanup left state: %v", err)
		}
	}
}

func smokeTransfer(t *testing.T, ctx context.Context, client *http.Client, address string, data []byte) {
	t.Helper()
	upload := request(t, ctx, client, "PUT", address, "application/octet-stream", "", bytes.NewReader(data))
	defer closeSmokeResponse(t, upload)
	if upload.StatusCode != 204 {
		t.Fatalf("streaming upload: %d", upload.StatusCode)
	}
	download := request(t, ctx, client, "GET", address, "", "", nil)
	defer closeSmokeResponse(t, download)
	hash := sha256.New()
	size, err := io.Copy(hash, download.Body)
	want := sha256.Sum256(data)
	if err != nil || size != int64(len(data)) || !bytes.Equal(hash.Sum(nil), want[:]) ||
		download.StatusCode != 200 || download.Trailer.Get(resultTrailer) != "ok" {
		t.Fatalf("streaming download: bytes=%d, status=%d, error=%v", size, download.StatusCode, err)
	}
}

func smokeReadDigest(t *testing.T, ctx context.Context, client *http.Client, address string, payload []byte) {
	t.Helper()
	code := `{"path":"/usr/bin/sha256sum","args":["/run/ju-jail-files/workspace/proof.bin"]}`
	reply := request(t, ctx, client, "POST", address+"/exec", "application/json", "", strings.NewReader(code))
	defer closeSmokeResponse(t, reply)
	var result sandbox.Result
	want := sha256.Sum256(payload)
	if err := json.NewDecoder(reply.Body).Decode(&result); err != nil || reply.StatusCode != 200 ||
		result.ExitCode != 0 || !strings.HasPrefix(string(result.Stdout), hex.EncodeToString(want[:])+" ") {
		t.Fatalf("guest SHA-256: HTTP %d, exit %d, %v", reply.StatusCode, result.ExitCode, err)
	}
}

func checkRealTTL(t *testing.T, ctx context.Context, client *http.Client, address string) {
	t.Helper()
	before := request(t, ctx, client, "GET", address, "", "", nil)
	defer closeSmokeResponse(t, before)
	var initial sandboxReply
	if err := json.NewDecoder(before.Body).Decode(&initial); err != nil || initial.State != "ready" || initial.ExpiresAt.IsZero() {
		t.Fatalf("cannot observe TTL before execution: %+v, %v", initial, err)
	}
	code := `{"path":"/bin/sleep","args":["25"]}`
	reply := request(t, ctx, client, "POST", address+"/exec", "application/json", "", strings.NewReader(code))
	defer closeSmokeResponse(t, reply)
	if time.Now().Before(initial.ExpiresAt) || reply.StatusCode == http.StatusOK {
		t.Fatal("guest execution outlived the sandbox TTL")
	}
	status := request(t, ctx, client, "GET", address, "", "", nil)
	defer closeSmokeResponse(t, status)
	var info sandboxReply
	if err := json.NewDecoder(status.Body).Decode(&info); err != nil ||
		status.StatusCode != http.StatusOK || (info.State != "closing" && info.State != "released") {
		t.Fatalf("TTL did not close the sandbox: %+v, %v", info, err)
	}
}

type interruptedUpload struct {
	cancel  context.CancelFunc
	started bool
}

func (r *interruptedUpload) Read(data []byte) (int, error) {
	if !r.started {
		r.started = true
		clear(data)
		return len(data), nil
	}
	r.cancel()
	return 0, context.Canceled
}

func checkRealCancel(t *testing.T, ctx context.Context, client *http.Client, address string) {
	t.Helper()
	run, cancel := context.WithCancel(ctx)
	defer cancel()
	body := &interruptedUpload{cancel: cancel}
	r, err := http.NewRequestWithContext(run, "PUT", address, body)
	if err != nil {
		t.Fatal(err)
	}
	r.Header.Set("Content-Type", "application/octet-stream")
	res, err := client.Do(r)
	if res != nil {
		closeSmokeResponse(t, res)
	}
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("expected canceled streaming request, got %v", err)
	}
}

func closeSmokeResponse(t *testing.T, response *http.Response) {
	t.Helper()
	if err := response.Body.Close(); err != nil {
		t.Error(err)
	}
}
