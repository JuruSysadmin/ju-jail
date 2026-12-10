package guest

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"strconv"
	"strings"
	"syscall"
)

// Probe opens one private Firecracker Unix connection and closes it before
// returning. Only refusal before the agent handshake is retryable.
func Probe(ctx context.Context, path string) error {
	ctx, cancel := context.WithTimeout(ctx, handshakeTimeout)
	defer cancel()
	var dialer net.Dialer
	conn, err := dialer.DialContext(ctx, "unix", path)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) || errors.Is(err, syscall.ECONNREFUSED) {
			return errors.Join(ErrUnavailable, err)
		}
		return fmt.Errorf("dial guest socket: %w", err)
	}
	return exchange(ctx, conn, func() error { return clientHandshake(conn) })
}

func clientHandshake(conn io.ReadWriter) error {
	// Retain buffered bytes for the framed reply after the transport ack.
	reader := bufio.NewReaderSize(conn, 32)
	if err := connectPort(conn, reader); err != nil {
		return err
	}
	if err := writeMessage(conn, message{Type: hello, Version: Version}); err != nil {
		return fmt.Errorf("send guest hello: %w", err)
	}
	reply, err := readMessage(reader)
	if err != nil {
		return fmt.Errorf("read guest hello acknowledgment: %w", err)
	}
	if reply.Version != Version || reply.Type == incompatible {
		return ErrVersion
	}
	if reply.Type != helloAck {
		return fmt.Errorf("%w: unexpected guest reply", ErrProtocol)
	}
	return nil
}

func connectPort(w io.Writer, reader *bufio.Reader) error {
	if err := writeAll(w, []byte("CONNECT "+strconv.Itoa(port)+"\n")); err != nil {
		if errors.Is(err, syscall.EPIPE) || errors.Is(err, syscall.ECONNRESET) {
			return errors.Join(ErrUnavailable, err)
		}
		return fmt.Errorf("request guest transport: %w", err)
	}
	line, err := reader.ReadSlice('\n')
	if err != nil {
		if (errors.Is(err, io.EOF) || errors.Is(err, syscall.ECONNRESET)) && len(line) == 0 {
			return errors.Join(ErrUnavailable, err)
		}
		return fmt.Errorf("read guest transport acknowledgment: %w", err)
	}
	number, ok := strings.CutPrefix(string(line[:len(line)-1]), "OK ")
	if assigned, err := strconv.ParseUint(number, 10, 32); !ok || err != nil || assigned == 0 {
		return fmt.Errorf("%w: invalid transport acknowledgment", ErrProtocol)
	}
	return nil
}
