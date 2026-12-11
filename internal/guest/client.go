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
	"time"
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
			return fmt.Errorf("dial guest socket: %w: %w", ErrUnavailable, err)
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
	if err := writeMessage(conn, message{Type: hello, Version: Version}, maxFrame); err != nil {
		return fmt.Errorf("send guest hello: %w", err)
	}
	reply, err := readMessage(reader, maxFrame)
	if err != nil {
		return fmt.Errorf("read guest hello acknowledgment: %w", err)
	}
	if reply.Version != Version || reply.Type == incompatible {
		return ErrVersion
	}
	if reply.Type != helloAck || !reply.handshakeOnly() {
		return fmt.Errorf("%w: unexpected guest reply", ErrProtocol)
	}
	return nil
}

func connectPort(w io.Writer, reader *bufio.Reader) error {
	if err := writeAll(w, []byte("CONNECT "+strconv.Itoa(port)+"\n")); err != nil {
		if errors.Is(err, syscall.EPIPE) || errors.Is(err, syscall.ECONNRESET) {
			return fmt.Errorf("request guest transport: %w: %w", ErrUnavailable, err)
		}
		return fmt.Errorf("request guest transport: %w", err)
	}
	line, err := reader.ReadSlice('\n')
	if err != nil {
		if (errors.Is(err, io.EOF) || errors.Is(err, syscall.ECONNRESET)) && len(line) == 0 {
			return fmt.Errorf("read guest transport acknowledgment: %w: %w", ErrUnavailable, err)
		}
		return fmt.Errorf("read guest transport acknowledgment: %w", err)
	}
	number, ok := strings.CutPrefix(string(line[:len(line)-1]), "OK ")
	if assigned, err := strconv.ParseUint(number, 10, 32); !ok || err != nil || assigned == 0 {
		return fmt.Errorf("%w: invalid transport acknowledgment", ErrProtocol)
	}
	return nil
}

// Execute submits a command once over a private connection. A valid terminal
// reply certifies guest cleanup. Losing the reply after submission cannot
// establish whether the command ran or whether cleanup has already finished.
func Execute(ctx context.Context, path string, command Command) (Result, error) {
	unknown := Result{ExitCode: -1}
	if err := command.validate(); err != nil {
		return unknown, err
	}
	frame, err := encodeMessage(message{Type: execRequest, Version: Version, Command: &command}, maxRequest)
	if err != nil {
		return unknown, fmt.Errorf("%w: encoded command exceeds request limit or is invalid", ErrInvalidCommand)
	}
	ctx, cancel := context.WithTimeout(ctx, command.duration()+cleanupTimeout+2*handshakeTimeout)
	defer cancel()
	conn, err := dialOperation(ctx, path)
	if err != nil {
		return unknown, errors.Join(ErrTransport, ctx.Err(), err)
	}

	return executeConnection(ctx, conn, frame)
}

func executeConnection(ctx context.Context, conn net.Conn, frame []byte) (Result, error) {
	unknown := Result{ExitCode: -1}
	result, status := unknown, execStatus("")
	submitted := false
	err := exchange(ctx, conn, func() error {
		reader, err := operationReader(ctx, conn)
		if err != nil {
			return err
		}
		submitted = true
		if err := writeAll(conn, frame); err != nil {
			return err
		}
		result, status, err = readExecResult(reader)
		return err
	})
	if status != "" {
		// A complete terminal reply wins a race with local cancellation.
		return result, status.err()
	}
	if submitted {
		err = errors.Join(ErrOutcomeUnknown, err)
	}
	if deadline, ok := ctx.Deadline(); ok && !time.Now().Before(deadline) {
		err = errors.Join(context.DeadlineExceeded, err)
	}
	return unknown, errors.Join(ErrTransport, err)
}

func operationReader(ctx context.Context, conn net.Conn) (*bufio.Reader, error) {
	reader := bufio.NewReaderSize(conn, 32)
	if err := conn.SetDeadline(earlierDeadline(deadlineOf(ctx), time.Now().Add(handshakeTimeout))); err != nil {
		return nil, err
	}
	if err := connectPort(conn, reader); err != nil {
		return nil, err
	}
	if err := conn.SetDeadline(deadlineOf(ctx)); err != nil {
		return nil, err
	}
	return reader, ctx.Err()
}

func dialOperation(ctx context.Context, path string) (net.Conn, error) {
	setup, cancel := context.WithTimeout(ctx, handshakeTimeout)
	defer cancel()
	var dialer net.Dialer
	return dialer.DialContext(setup, "unix", path)
}

func deadlineOf(ctx context.Context) time.Time {
	deadline, _ := ctx.Deadline()
	return deadline
}

func readExecResult(reader io.Reader) (Result, execStatus, error) {
	unknown := Result{ExitCode: -1}
	reply, err := readMessage(reader, maxReply)
	if err != nil {
		return unknown, "", err
	}
	if reply.Version != Version || reply.Type == incompatible {
		return unknown, "", ErrVersion
	}
	r := reply.Result
	if reply.Type != execReply || reply.File != nil || reply.Command != nil || r == nil || r.ExitCode == nil || errors.Is(reply.Status.err(), ErrProtocol) ||
		len(r.Stdout) > maxOutput || len(r.Stderr) > maxOutput || !validExitCode(reply.Status, *r.ExitCode) {
		return unknown, "", ErrProtocol
	}
	return Result{Stdout: r.Stdout, Stderr: r.Stderr, ExitCode: *r.ExitCode}, reply.Status, nil
}

func validExitCode(status execStatus, code int) bool {
	if status == execOK {
		return code >= 0 && code <= 255
	}
	return code == -1
}

func earlierDeadline(a, b time.Time) time.Time {
	if !a.IsZero() && a.Before(b) {
		return a
	}
	return b
}
