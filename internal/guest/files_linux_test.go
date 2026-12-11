package guest

import (
	"bytes"
	"context"
	"errors"
	"io"
	"io/fs"
	"net"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"golang.org/x/sys/unix"
)

func testWorkspace(t *testing.T) workspaceFiles {
	t.Helper()
	w, err := openWorkspace(t.TempDir(), t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := w.close(); err != nil {
			t.Error(err)
		}
	})
	return w
}

func TestWorkspaceFilesRoundTrip(t *testing.T) {
	w := testWorkspace(t)
	ctx := t.Context()
	if err := os.Mkdir(filepath.Join(w.root.Name(), "nested"), 0o700); err != nil {
		t.Fatal(err)
	}
	for _, data := range [][]byte{bytes.Repeat([]byte{0, 255}, MaxFileBytes/2), {}, []byte("texto\n")} {
		if err := w.write(ctx, "nested/result", data); err != nil {
			t.Fatal(err)
		}
		got, err := w.read(ctx, "nested/result")
		if err != nil || !bytes.Equal(got, data) {
			t.Fatalf("round trip, got %d of %d bytes: %v", len(got), len(data), err)
		}
	}
	canceled, cancel := context.WithCancel(ctx)
	cancel()
	if err := w.write(canceled, "nested/result", nil); !errors.Is(err, context.Canceled) {
		t.Fatalf("canceled write: %v", err)
	}
	got, err := w.read(ctx, "nested/result")
	if err != nil || string(got) != "texto\n" {
		t.Fatalf("canceled write modified destination: %q, %v", got, err)
	}
}

func TestWorkspaceRejectsUnsafeEntries(t *testing.T) {
	w := testWorkspace(t)
	root, outside := w.root.Name(), t.TempDir()
	victim := filepath.Join(outside, "victim")
	if err := os.WriteFile(victim, []byte("outside"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := errors.Join(
		os.Symlink(victim, filepath.Join(root, "symlink")),
		os.Symlink(outside, filepath.Join(root, "parent")),
		os.Link(victim, filepath.Join(root, "hardlink")),
		unix.Mkfifo(filepath.Join(root, "fifo"), 0o600),
		os.Mkdir(filepath.Join(root, "dir"), 0o700),
	); err != nil {
		t.Fatal(err)
	}
	listener, err := net.ListenUnix("unix", &net.UnixAddr{Name: filepath.Join(root, "socket"), Net: "unix"})
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		if err := listener.Close(); err != nil {
			t.Error(err)
		}
	}()
	for _, test := range []struct {
		name string
		want fileStatus
	}{
		{"symlink", fileType},
		{"parent/victim", filePath},
		{"hardlink", fileType},
		{"fifo", fileType},
		{"socket", fileType},
		{"dir", fileType},
		{"../victim", filePath},
		{"/etc/passwd", filePath},
		{"dir//file", filePath},
		{"dir/../file", filePath},
		{"dir/./file", filePath},
		{"file\x00", filePath},
		{"missing", fileMissing},
		{"missing/child", fileMissing},
	} {
		if got := workspaceStatus(t, w, fileRead, test.name, nil); got != test.want {
			t.Errorf("read %q: %s, want %s", test.name, got, test.want)
		}
		if test.name != "missing" {
			data := []byte("new")
			if got := workspaceStatus(t, w, fileWrite, test.name, &data); got != test.want {
				t.Errorf("write %q: %s, want %s", test.name, got, test.want)
			}
		}
	}
	assertWorkspaceFixture(t, victim, "outside")
}

func workspaceStatus(t *testing.T, w workspaceFiles, op messageType, name string, data *[]byte) fileStatus {
	t.Helper()
	reply, err := w.run(t.Context(), op, &fileMessage{Path: name, Data: data})
	if err != nil {
		t.Fatal(err)
	}
	return reply.Status
}

func assertWorkspaceFixture(t *testing.T, filename, want string) {
	t.Helper()
	got, err := os.ReadFile(filename) // #nosec G304 -- temporary fixture owned by this test.
	if err != nil || string(got) != want {
		t.Fatalf("fixture changed: %q, %v", got, err)
	}
}

func TestWorkspaceFileSizePermissionsAndFullDevice(t *testing.T) {
	w := testWorkspace(t)
	large := bytes.Repeat([]byte{1}, MaxFileBytes+1)
	root := w.root.Name()
	if err := os.WriteFile(filepath.Join(root, "large"), large, 0o600); err != nil {
		t.Fatal(err)
	}
	if got := workspaceStatus(t, w, fileRead, "large", nil); got != fileLimit {
		t.Errorf("oversized read status: %s", got)
	}
	if got := workspaceStatus(t, w, fileWrite, "new", &large); got != fileLimit {
		t.Errorf("oversized write status: %s", got)
	}
	if _, err := os.Stat(filepath.Join(root, "new")); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("oversized write created a destination: %v", err)
	}
	if os.Geteuid() != 0 {
		testWorkspacePermissions(t, w)
	}
	full, err := os.OpenFile("/dev/full", os.O_WRONLY, 0)
	if err != nil {
		t.Fatal(err)
	}
	if err := errors.Join(writeAll(full, []byte("data")), full.Close()); statusForFile(err) != fileNoSpace {
		t.Fatalf("full device: %v", err)
	}
}

func testWorkspacePermissions(t *testing.T, w workspaceFiles) {
	t.Helper()
	if err := os.WriteFile(filepath.Join(w.root.Name(), "denied"), []byte("data"), 0); err != nil {
		t.Fatal(err)
	}
	dir := filepath.Join(w.root.Name(), "readonly")
	if err := os.Mkdir(dir, 0o500); err != nil {
		t.Fatal(err)
	}
	if got := workspaceStatus(t, w, fileRead, "denied", nil); got != filePermission {
		t.Errorf("unreadable file status: %s", got)
	}
	data := []byte("new")
	if got := workspaceStatus(t, w, fileWrite, "readonly/result", &data); got != filePermission {
		t.Errorf("unwritable directory status: %s", got)
	}
}

func TestWorkspacePartialWritePreservesDestination(t *testing.T) {
	w := testWorkspace(t)
	if err := w.write(t.Context(), "result", []byte("original")); err != nil {
		t.Fatal(err)
	}
	cmd := exec.CommandContext(t.Context(), "/proc/self/exe", "-test.run=^TestWorkspacePartialWriteProcess$")
	cmd.Env = append(os.Environ(), "JJ_PARTIAL_ROOT="+w.root.Name(), "JJ_PARTIAL_STAGE="+w.staging.Name())
	// Hold the subprocess outside the main test process's resource limits.
	output, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("partial write subprocess: %v\n%s", err, output)
	}
	assertWorkspaceFixture(t, filepath.Join(w.root.Name(), "result"), "original")
	entries, err := os.ReadDir(w.staging.Name())
	if err != nil || len(entries) != 0 {
		t.Fatalf("partial upload cleanup: %v, %v", entries, err)
	}
}

func TestWorkspacePartialWriteProcess(t *testing.T) {
	root, stage := os.Getenv("JJ_PARTIAL_ROOT"), os.Getenv("JJ_PARTIAL_STAGE")
	if root == "" || stage == "" {
		return
	}
	w, err := openWorkspace(root, stage)
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		if err := w.close(); err != nil {
			t.Error(err)
		}
	}()
	signal.Ignore(unix.SIGXFSZ)
	if err := unix.Setrlimit(unix.RLIMIT_FSIZE, &unix.Rlimit{Cur: 4096, Max: 4096}); err != nil {
		t.Fatal(err)
	}
	if err := w.write(t.Context(), "result", bytes.Repeat([]byte{7}, MaxFileBytes)); !errors.Is(err, unix.EFBIG) {
		t.Fatalf("expected partial write error: %v", err)
	}
}

func TestWorkspaceConcurrentPathReplacement(t *testing.T) {
	w := testWorkspace(t)
	root, outside := w.root.Name(), t.TempDir()
	safe := filepath.Join(root, "entry")
	swap := filepath.Join(root, "swap")
	victim := filepath.Join(outside, "file")
	if err := errors.Join(os.Mkdir(safe, 0o700), os.Symlink(outside, swap), os.WriteFile(victim, []byte("outside"), 0o600)); err != nil {
		t.Fatal(err)
	}
	if err := w.write(t.Context(), "entry/file", []byte("inside")); err != nil {
		t.Fatal(err)
	}
	started, done := make(chan struct{}), make(chan error, 1)
	go func() {
		close(started)
		for range 200 {
			if err := unix.Renameat2(unix.AT_FDCWD, safe, unix.AT_FDCWD, swap, unix.RENAME_EXCHANGE); err != nil {
				done <- err
				return
			}
		}
		done <- nil
	}()
	<-started
	for range 80 {
		data, err := w.read(t.Context(), "entry/file")
		if err == nil && string(data) != "inside" {
			t.Errorf("read escaped workspace: %q", data)
		}
		if status := statusForFile(err); status != fileOK && status != filePath && status != fileType {
			t.Errorf("unexpected concurrent read error: %v", err)
		}
		err = w.write(t.Context(), "entry/file", []byte("inside"))
		if status := statusForFile(err); status != fileOK && status != filePath {
			t.Errorf("unexpected concurrent write error: %v", err)
		}
	}
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	assertWorkspaceFixture(t, victim, "outside")
}

func TestFileWireExchange(t *testing.T) {
	w := testWorkspace(t)
	for _, data := range [][]byte{{}, bytes.Repeat([]byte{0, 255}, MaxFileBytes/2)} {
		// ASCII controls consume six JSON bytes each. The maximal path and
		// Base64 payload still fit within the preallocation frame limit.
		name := strings.Join([]string{
			strings.Repeat("\x01", 255), strings.Repeat("\x01", 255),
			strings.Repeat("\x01", 255), strings.Repeat("\x01", 255),
		}, "/")
		frame, err := encodeMessage(message{Type: fileWrite, Version: Version, File: &fileMessage{Path: name, Data: &data}}, maxRequest)
		if err != nil || len(frame) > maxRequest+4 {
			t.Fatalf("maximum encoded request: %d, %v", len(frame), err)
		}
		if _, err := testFileConnection(t, w, fileWrite, fileMessage{Path: "data", Data: &data}); err != nil {
			t.Fatal(err)
		}
		got, err := testFileConnection(t, w, fileRead, fileMessage{Path: "data"})
		if err != nil || !bytes.Equal(got, data) {
			t.Fatalf("wire file, got %d of %d bytes: %v", len(got), len(data), err)
		}
	}
}

func testFileConnection(t *testing.T, w workspaceFiles, op messageType, request fileMessage) ([]byte, error) {
	t.Helper()
	frame, err := encodeMessage(message{Type: op, Version: Version, File: &request}, maxRequest)
	if err != nil {
		t.Fatal(err)
	}
	client, server := net.Pipe()
	served := make(chan error, 1)
	go func() {
		served <- exchange(t.Context(), server, func() error {
			if err := fakeFileAck(server); err != nil {
				return err
			}
			return serveOperation(t.Context(), server, nil, &w)
		})
	}()
	ctx, cancel := context.WithTimeout(t.Context(), 3*time.Second)
	defer cancel()
	data, err := fileConnection(ctx, client, op, frame)
	if serverErr := <-served; serverErr != nil {
		t.Fatal(serverErr)
	}
	return data, err
}

func fakeFileAck(conn io.ReadWriter) error {
	// The Firecracker transport consumes CONNECT before forwarding a frame.
	var connect [13]byte
	if _, err := io.ReadFull(conn, connect[:]); err != nil {
		return err
	}
	if string(connect[:]) != "CONNECT 4050\n" {
		return ErrProtocol
	}
	return writeAll(conn, []byte("OK 7\n"))
}

func TestFileDisconnectAndDeadline(t *testing.T) {
	for _, op := range []messageType{fileRead, fileWrite} {
		t.Run(string(op), func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) { testFileDeadline(t, op) })
		})
	}
}

func testFileDeadline(t *testing.T, op messageType) {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), time.Second)
	defer cancel()
	client, server := net.Pipe()
	served := make(chan error, 1)
	go func() {
		served <- exchange(t.Context(), server, func() error {
			if err := fakeFileAck(server); err != nil {
				return err
			}
			if _, err := readMessage(server, maxRequest); err != nil {
				return err
			}
			var extra [1]byte
			_, err := server.Read(extra[:])
			return err
		})
	}()
	frame, err := encodeMessage(message{Type: op, Version: Version, File: &fileMessage{Path: "target"}}, maxRequest)
	if err != nil {
		t.Fatal(err)
	}
	_, err = fileConnection(ctx, client, op, frame)
	if !errors.Is(err, context.DeadlineExceeded) || !errors.Is(err, ErrTransport) ||
		errors.Is(err, ErrOutcomeUnknown) != (op == fileWrite) {
		t.Errorf("deadline for %s: %v", op, err)
	}
	if err := <-served; !errors.Is(err, io.EOF) {
		t.Errorf("client did not close connection: %v", err)
	}
}
