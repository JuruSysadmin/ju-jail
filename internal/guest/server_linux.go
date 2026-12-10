package guest

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"

	"github.com/mdlayher/vsock"
	"golang.org/x/sys/unix"
)

// Serve listens inside the Linux guest. A single bounded exchange is handled
// at a time. Closing the listener and active connection interrupts both waits.
func Serve(ctx context.Context, logger *slog.Logger) error {
	listener, err := vsock.ListenContextID(unix.VMADDR_CID_ANY, port, nil)
	if err != nil {
		return fmt.Errorf("open guest vsock listener: %w", err)
	}
	return serve(ctx, listener, logger)
}

func serve(ctx context.Context, listener net.Listener, logger *slog.Logger) (err error) {
	closed := make(chan error, 1)
	stop := context.AfterFunc(ctx, func() { closed <- listener.Close() })
	defer func() {
		if stop() {
			err = errors.Join(err, listener.Close())
		} else {
			err = errors.Join(err, <-closed)
		}
	}()
	for ctx.Err() == nil {
		conn, err := listener.Accept()
		if err != nil {
			if ctx.Err() != nil && errors.Is(err, net.ErrClosed) {
				return nil
			}
			return fmt.Errorf("accept guest connection: %w", err)
		}
		peer, ok := conn.RemoteAddr().(*vsock.Addr)
		if !ok || peer.ContextID != vsock.Host {
			if err := conn.Close(); err != nil {
				return fmt.Errorf("close rejected guest connection: %w", err)
			}
			continue
		}
		request, cancel := context.WithTimeout(ctx, handshakeTimeout)
		err = exchange(request, conn, func() error { return serverHandshake(conn) })
		cancel()
		if err != nil && ctx.Err() == nil {
			// Peer data never reaches the journal. The systemd unit limits logs.
			logger.DebugContext(ctx, "guest handshake did not complete")
		}
	}
	return nil
}

func serverHandshake(conn io.ReadWriter) error {
	request, err := readMessage(conn)
	if err != nil {
		return err
	}
	if request.Type != hello {
		return ErrProtocol
	}
	if request.Version != Version {
		return writeMessage(conn, message{Type: incompatible, Version: Version})
	}
	return writeMessage(conn, message{Type: helloAck, Version: Version})
}
