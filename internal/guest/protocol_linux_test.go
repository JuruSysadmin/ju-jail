package guest

import (
	"bufio"
	"bytes"
	"context"
	"encoding/binary"
	"errors"
	"io"
	"log/slog"
	"net"
	"testing"
	"testing/synctest"
	"time"

	"github.com/mdlayher/vsock"
)

type byteWriter struct{ io.Writer }

func (w byteWriter) Write(p []byte) (int, error) { return w.Writer.Write(p[:1]) }

type byteReader struct{ io.Reader }

func (r byteReader) Read(p []byte) (int, error) { return r.Reader.Read(p[:1]) }

func TestPartialHandshakeFrames(t *testing.T) {
	var wire bytes.Buffer
	want := message{Type: hello, Version: Version}
	if err := writeMessage(byteWriter{&wire}, want, maxFrame); err != nil {
		t.Fatal(err)
	}
	if got, err := readMessage(byteReader{&wire}, maxFrame); err != nil || got != want {
		t.Fatalf("frame = %+v, %v", got, err)
	}
}

func TestInvalidHandshakeFrames(t *testing.T) {
	for _, tc := range []struct {
		name string
		size uint32
		body string
		want error
	}{
		{"empty", 0, "", ErrProtocol},
		{"oversize with no payload", maxFrame + 1, "", ErrProtocol},
		{"truncated", 2, "{", io.ErrUnexpectedEOF},
		{"unknown field", 38, `{"type":"hello","version":1,"extra":0}`, ErrProtocol},
		{"duplicate field", 40, `{"type":"hello","version":1,"version":1}`, ErrProtocol},
		{"trailing value", 30, `{"type":"hello","version":1}{}`, ErrProtocol},
		{"missing version", 16, `{"type":"hello"}`, ErrProtocol},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var frame [4]byte
			binary.BigEndian.PutUint32(frame[:], tc.size)
			input := append(frame[:], tc.body...)
			if _, err := readMessage(bytes.NewReader(input), maxFrame); !errors.Is(err, tc.want) {
				t.Fatalf("expected %v, got %v", tc.want, err)
			}
		})
	}
}

func TestTransportAndVersionHandshake(t *testing.T) {
	for _, tc := range []struct {
		name, ack string
		reply     message
		want      error
	}{
		{"valid", "OK 1073741824\n", message{Type: helloAck, Version: Version}, nil},
		{"closed before acknowledgment", "", message{}, ErrUnavailable},
		{"invalid acknowledgment", "OK 0\n", message{}, ErrProtocol},
		{"invalid type", "OK 123\n", message{Type: hello, Version: Version}, ErrProtocol},
		{"incompatible", "OK 123\n", message{Type: incompatible, Version: Version + 1}, ErrVersion},
		{"wrong version", "OK 123\n", message{Type: helloAck, Version: Version + 1}, ErrVersion},
	} {
		t.Run(tc.name, func(t *testing.T) {
			// A scripted stream keeps framing tests independent of scheduling.
			var stream bytes.Buffer
			stream.WriteString(tc.ack)
			if tc.reply.Type != "" {
				if err := writeMessage(&stream, tc.reply, maxFrame); err != nil {
					t.Fatal(err)
				}
			}
			var written bytes.Buffer
			rw := struct {
				io.Reader
				io.Writer
			}{&stream, &written}
			if err := clientHandshake(rw); !errors.Is(err, tc.want) {
				t.Fatalf("expected %v, got %v", tc.want, err)
			}
			assertHandshakeRequest(t, &written, tc.reply.Type != "")
		})
	}
}

func assertHandshakeRequest(t *testing.T, written io.Reader, sentHello bool) {
	t.Helper()
	reader := bufio.NewReader(written)
	request, err := reader.ReadString('\n')
	if err != nil || request != "CONNECT 4050\n" {
		t.Fatalf("request = %q, %v", request, err)
	}
	if sentHello {
		got, err := readMessage(reader, maxFrame)
		if err != nil || got != (message{Type: hello, Version: Version}) {
			t.Fatalf("hello = %+v, %v", got, err)
		}
	}
}

func TestAgentVersionResponse(t *testing.T) {
	for _, version := range []uint16{Version, Version + 1} {
		var input bytes.Buffer
		if err := writeMessage(&input, message{Type: hello, Version: version}, maxFrame); err != nil {
			t.Fatal(err)
		}
		conn, peer := net.Pipe()
		done := make(chan error, 1)
		go func() {
			done <- exchange(t.Context(), conn, func() error { return serveOperation(t.Context(), conn, nil, nil) })
		}()
		if _, err := io.Copy(peer, &input); err != nil {
			t.Fatal(err)
		}
		want := helloAck
		if version != Version {
			want = incompatible
		}
		reply, err := readMessage(peer, maxFrame)
		if err != nil || reply != (message{Type: want, Version: Version}) {
			t.Fatalf("reply = %+v, %v", reply, err)
		}
		if err := errors.Join(peer.Close(), <-done); err != nil {
			t.Fatal(err)
		}
	}
}

func TestExchangeCancellationClosesActiveConnection(t *testing.T) {
	conn, peer := net.Pipe()
	t.Cleanup(func() {
		if err := peer.Close(); err != nil {
			t.Error(err)
		}
	})
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	entered := make(chan struct{})
	result := make(chan error, 1)
	go func() {
		result <- exchange(ctx, conn, func() error {
			close(entered)
			_, err := readMessage(conn, maxFrame)
			return err
		})
	}()
	<-entered
	cancel()
	select {
	case err := <-result:
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("cancellation = %v", err)
		}
	case <-time.After(time.Second):
		t.Fatal("canceled exchange did not finish")
	}
	var b [1]byte
	if _, err := peer.Read(b[:]); !errors.Is(err, io.EOF) {
		t.Fatalf("connection remained open: %v", err)
	}
}

type agentTestListener struct {
	calls    chan struct{}
	incoming chan net.Conn
	closed   chan struct{}
}

func (l agentTestListener) Accept() (net.Conn, error) {
	l.calls <- struct{}{}
	select {
	case conn := <-l.incoming:
		return conn, nil
	case <-l.closed:
		return nil, net.ErrClosed
	}
}

func (l agentTestListener) Close() error   { close(l.closed); return nil }
func (l agentTestListener) Addr() net.Addr { return &vsock.Addr{} }

type agentTestHost struct{ net.Conn }

func (agentTestHost) RemoteAddr() net.Addr { return &vsock.Addr{ContextID: vsock.Host} }

func TestAgentServerStopsWhileIdleOrHandlingHandshake(t *testing.T) {
	for _, name := range []string{"idle", "active"} {
		t.Run(name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) { verifyServerShutdown(t, name == "active") })
		})
	}
}

func verifyServerShutdown(t *testing.T, active bool) {
	t.Helper()
	l := agentTestListener{make(chan struct{}, 2), make(chan net.Conn), make(chan struct{})}
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	result := make(chan error, 1)
	go func() { result <- serve(ctx, l, slog.New(slog.DiscardHandler), nil, nil) }()
	<-l.calls
	if active {
		conn, peer := net.Pipe()
		// The exchange is blocked reading a frame from this host.
		l.incoming <- agentTestHost{Conn: conn}
		synctest.Wait()
		if len(l.calls) != 0 {
			t.Error("agent accepted a second connection during an exchange")
		}
		cancel()
		if _, err := peer.Read(make([]byte, 1)); !errors.Is(err, io.EOF) {
			t.Errorf("agent left the active connection open: %v", err)
		}
		if err := peer.Close(); err != nil {
			t.Error(err)
		}
	}
	cancel()
	if err := <-result; err != nil {
		t.Errorf("canceling agent server: %v", err)
	}
	select {
	case <-l.closed:
	default:
		t.Error("agent left its listener open")
	}
}
