package guest

import (
	"bytes"
	"context"
	"crypto/sha256"
	"errors"
	"io"
	"io/fs"
	"net"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"testing/synctest"
	"time"
)

type streamReaderFunc func([]byte) (int, error)

func (read streamReaderFunc) Read(p []byte) (int, error) { return read(p) }

func streamPipe(t *testing.T, ctx context.Context, serveOp func(net.Conn) error) (net.Conn, <-chan error) {
	t.Helper()
	client, server := net.Pipe()
	done := make(chan error, 1)
	go func() {
		done <- exchange(ctx, server, func() error {
			if err := fakeFileAck(server); err != nil {
				return err
			}
			return serveOp(server)
		})
	}()
	return client, done
}

func testStreamOperation(t *testing.T, w workspaceFiles, op messageType, name string, source io.Reader, destination io.Writer) error {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	conn, done := streamPipe(t, ctx, func(peer net.Conn) error {
		return serveOperation(ctx, peer, nil, &w)
	})
	err := streamConnection(ctx, conn, name, op, source, destination)
	if server := <-done; err == nil && server != nil {
		t.Fatal(server)
	}
	return err
}

func TestStreamFilesRoundTrip(t *testing.T) {
	w := testWorkspace(t)
	pattern := bytes.Repeat([]byte{0, 255, 'z', 42}, streamChunk/4)
	for _, test := range []struct {
		name   string
		data   []byte
		repeat int
	}{
		{"empty", nil, 1},
		{"text", []byte("texto\n"), 1},
		{"binary", pattern[:12], 1},
		{"large", pattern, (30 << 20) / streamChunk},
	} {
		t.Run(test.name, func(t *testing.T) {
			want := sha256.New()
			source := streamReaderFunc(func(p []byte) (int, error) {
				if test.repeat == 0 || len(test.data) == 0 {
					return 0, io.EOF
				}
				test.repeat--
				return copy(p, test.data), nil
			})
			size := len(test.data) * test.repeat
			for range test.repeat {
				want.Write(test.data)
			}
			if err := testStreamOperation(t, w, fileUpload, "result", source, nil); err != nil {
				t.Fatal(err)
			}
			got := sha256.New()
			var count int
			dest := streamWriterFunc(func(p []byte) (int, error) {
				count += len(p)
				return got.Write(p)
			})
			if err := testStreamOperation(t, w, fileDownload, "result", nil, dest); err != nil ||
				count != size || !bytes.Equal(got.Sum(nil), want.Sum(nil)) {
				t.Fatalf("download size=%d expected=%d: %v", count, size, err)
			}
			assertStagingEmpty(t, w)
		})
	}
}

func TestStreamFaultsPreservePublication(t *testing.T) {
	w := testWorkspace(t)
	if err := w.write(t.Context(), "result", []byte("original")); err != nil {
		t.Fatal(err)
	}
	var valid bytes.Buffer
	totals, err := sendStreamBody(t.Context(), &valid, strings.NewReader("replacement"))
	if err != nil {
		t.Fatal(err)
	}
	if err := finishStream(&valid, totals); err != nil {
		t.Fatal(err)
	}
	packet := valid.Bytes()
	badDigest, badSize := bytes.Clone(packet), bytes.Clone(packet)
	badDigest[len(badDigest)-1] ^= 1
	badSize[len(badSize)-sha256.Size-1] ^= 1
	for _, tc := range []struct {
		name string
		body []byte
		want error
	}{
		{"incomplete chunk", packet[:5], io.ErrUnexpectedEOF},
		{"missing trailer", packet[:15], io.EOF},
		{"bad digest", badDigest, ErrFileIntegrity},
		{"bad size", badSize, ErrFileIntegrity},
		{"oversize chunk", []byte{0, 1, 0, 1}, ErrProtocol},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if err := w.receiveUpload(t.Context(), bytes.NewReader(tc.body), "result", nil); !errors.Is(err, tc.want) {
				t.Fatalf("got %v, want %v", err, tc.want)
			}
			assertWorkspaceFixture(t, filepath.Join(w.root.Name(), "result"), "original")
			assertStagingEmpty(t, w)
		})
	}
}

func TestStreamLocalIOAndLimits(t *testing.T) {
	w := testWorkspace(t)
	if err := w.write(t.Context(), "result", []byte("original")); err != nil {
		t.Fatal(err)
	}
	fault := errors.New("caller I/O failed")
	reader := streamReaderFunc(func(p []byte) (int, error) { return copy(p, "partial"), fault })
	writer := streamWriterFunc(func(p []byte) (int, error) { return min(2, len(p)), fault })
	if err := testStreamOperation(t, w, fileUpload, "result", reader, nil); !errors.Is(err, fault) || errors.Is(err, ErrOutcomeUnknown) {
		t.Fatalf("reader error: %v", err)
	}
	if err := testStreamOperation(t, w, fileDownload, "result", nil, writer); !errors.Is(err, fault) {
		t.Fatalf("writer error: %v", err)
	}
	if err := testStreamOperation(t, w, fileDownload, "missing", nil, io.Discard); !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("missing download: %v", err)
	}
	assertWorkspaceFixture(t, filepath.Join(w.root.Name(), "result"), "original")
	source := streamReaderFunc(func(p []byte) (int, error) { return len(p), nil })
	if _, err := sendStreamBody(t.Context(), io.Discard, source); !errors.Is(err, ErrFileLimit) {
		t.Fatalf("oversized source: %v", err)
	}
	f, err := os.Create(filepath.Join(w.root.Name(), "oversize"))
	if err != nil {
		t.Fatal(err)
	}
	if err := errors.Join(f.Truncate(MaxStreamBytes+1), f.Close()); err != nil {
		t.Fatal(err)
	}
	if err := testStreamOperation(t, w, fileDownload, "oversize", nil, io.Discard); !errors.Is(err, ErrFileLimit) {
		t.Fatalf("oversized download: %v", err)
	}
	assertStagingEmpty(t, w)
}

func TestDownloadDetectsMutation(t *testing.T) {
	w := testWorkspace(t)
	name := filepath.Join(w.root.Name(), "result")
	if err := os.WriteFile(name, make([]byte, 2*streamChunk), 0o600); err != nil {
		t.Fatal(err)
	}
	writer := streamWriterFunc(func(p []byte) (int, error) {
		return len(p), os.Truncate(name, 0)
	})
	if err := testStreamOperation(t, w, fileDownload, "result", nil, writer); !errors.Is(err, ErrFileChanged) {
		t.Fatalf("concurrent mutation: %v", err)
	}
}

func TestStreamDisconnectAndDeadline(t *testing.T) {
	for _, tc := range []struct {
		name    string
		op      messageType
		wait    bool
		want    error
		unknown bool
	}{
		{"upload commit without reply", fileUpload, false, io.EOF, true},
		{"upload deadline after commit", fileUpload, true, context.DeadlineExceeded, true},
		{"download disconnect", fileDownload, false, io.ErrUnexpectedEOF, false},
		{"download deadline", fileDownload, true, context.DeadlineExceeded, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				err := interruptedStream(t, tc.op, tc.wait)
				if !errors.Is(err, tc.want) || !errors.Is(err, ErrTransport) || errors.Is(err, ErrOutcomeUnknown) != tc.unknown {
					t.Errorf("transfer: %v", err)
				}
			})
		})
	}
}

func interruptedStream(t *testing.T, op messageType, wait bool) error {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), time.Second)
	defer cancel()
	conn, done := streamPipe(t, t.Context(), func(peer net.Conn) error {
		if _, err := readMessage(peer, maxRequest); err != nil {
			return err
		}
		if err := partialStreamReply(t.Context(), peer, op); err != nil || !wait {
			return err
		}
		var extra [1]byte
		_, err := peer.Read(extra[:])
		if errors.Is(err, io.EOF) {
			return nil
		}
		return err
	})
	err := streamConnection(ctx, conn, "result", op, strings.NewReader("source"), io.Discard)
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	return err
}

func partialStreamReply(ctx context.Context, peer net.Conn, op messageType) error {
	if op == fileUpload {
		return receiveStream(ctx, peer, io.Discard)
	}
	return writeAll(peer, []byte{0, 0, 0, 2, 'x'})
}

func TestStreamBackpressureAndCancel(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		sink, sender := net.Pipe()
		defer func() {
			if err := sink.Close(); err != nil {
				t.Error(err)
			}
		}()
		reads := make(chan int, 1)
		source := streamReaderFunc(func(p []byte) (int, error) {
			reads <- len(p)
			return len(p), nil
		})
		result := make(chan error, 1)
		go func() {
			result <- exchange(ctx, sender, func() error {
				_, err := sendStreamBody(ctx, sender, source)
				return err
			})
		}()
		if got := <-reads; got != streamChunk {
			t.Errorf("read buffer = %d, want %d", got, streamChunk)
		}
		synctest.Wait()
		select {
		case <-reads:
			t.Error("read ahead while the first frame was blocked")
		default:
		}
		cancel()
		if err := <-result; !errors.Is(err, context.Canceled) {
			t.Errorf("cancel: %v", err)
		}
	})
}

func assertStagingEmpty(t *testing.T, workspace workspaceFiles) {
	t.Helper()
	entries, err := os.ReadDir(workspace.staging.Name())
	if err != nil || len(entries) != 0 {
		t.Fatalf("staging has %d entries: %v", len(entries), err)
	}
}

func TestStreamCancellationBetweenPartialWrites(t *testing.T) {
	var wire bytes.Buffer
	total, err := sendStreamBody(t.Context(), &wire, strings.NewReader("payload"))
	if err != nil {
		t.Fatal(err)
	}
	if err := finishStream(&wire, total); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	var calls int
	writer := streamWriterFunc(func([]byte) (int, error) {
		calls++
		cancel()
		return 1, nil
	})
	if err := receiveStream(ctx, &wire, writer); !errors.Is(err, context.Canceled) || calls != 1 {
		t.Fatalf("writer calls=%d, error=%v", calls, err)
	}
}

func TestStreamDrainsFullWorkspace(t *testing.T) {
	f, err := os.OpenFile("/dev/full", os.O_WRONLY, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		if err := f.Close(); err != nil {
			t.Error(err)
		}
	}()
	var wire bytes.Buffer
	total, err := sendStreamBody(t.Context(), &wire, bytes.NewReader(make([]byte, 2*streamChunk)))
	if err != nil {
		t.Fatal(err)
	}
	if err := finishStream(&wire, total); err != nil {
		t.Fatal(err)
	}
	sink := uploadSink{file: f}
	if err := receiveStream(t.Context(), &wire, &sink); err != nil || wire.Len() != 0 || statusForFile(sink.err) != fileNoSpace {
		t.Fatalf("failed upload left %d unread bytes or lost ENOSPC: %v; %v", wire.Len(), sink.err, err)
	}
}
