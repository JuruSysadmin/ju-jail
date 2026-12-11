package guest

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"time"

	"github.com/mdlayher/vsock"
	"golang.org/x/sys/unix"
)

type executor func(context.Context, Command) (Result, execStatus, error)

// Serve runs inside the Linux guest service. It accepts only host peers
// and handles one connection at a time, including command cleanup.
func Serve(ctx context.Context, logger *slog.Logger) (failure error) {
	if err := checkExecutionService(); err != nil {
		return err
	}
	files, err := prepareWorkspace()
	if err != nil {
		return fmt.Errorf("prepare guest workspace: %w", err)
	}
	defer func() { failure = errors.Join(failure, files.close()) }()
	listener, err := vsock.ListenContextID(unix.VMADDR_CID_ANY, port, nil)
	if err != nil {
		return fmt.Errorf("open guest vsock listener: %w", err)
	}
	return serve(ctx, listener, logger, runCommand, &files)
}

func serve(ctx context.Context, listener net.Listener, logger *slog.Logger, execute executor, files *workspaceFiles) (err error) {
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
		if !isHostPeer(conn) {
			if err := conn.Close(); err != nil {
				return fmt.Errorf("close rejected guest connection: %w", err)
			}
			continue
		}
		err = exchange(ctx, conn, func() error { return serveOperation(ctx, conn, execute, files) })
		if errors.Is(err, errSupervisor) {
			// systemd kills the entire service cgroup if the supervisor
			// cannot establish cleanup. No additional command is accepted.
			return errSupervisor
		}
		logExchangeFailure(ctx, logger, err)
	}
	return nil
}

func isHostPeer(conn net.Conn) bool {
	peer, ok := conn.RemoteAddr().(*vsock.Addr)
	return ok && peer.ContextID == vsock.Host
}

func logExchangeFailure(ctx context.Context, logger *slog.Logger, err error) {
	if err != nil && ctx.Err() == nil {
		logger.DebugContext(ctx, "guest exchange did not complete")
	}
}

func serveOperation(ctx context.Context, conn net.Conn, execute executor, files *workspaceFiles) error {
	if err := conn.SetDeadline(time.Now().Add(handshakeTimeout)); err != nil {
		return err
	}
	request, err := readMessage(conn, maxRequest)
	if err != nil {
		return err
	}
	if request.Version != Version {
		return writeMessage(conn, message{Type: incompatible, Version: Version}, maxFrame)
	}
	if request.Type == hello && request.handshakeOnly() {
		return writeMessage(conn, message{Type: helloAck, Version: Version}, maxFrame)
	}
	if request.Type == fileRead || request.Type == fileWrite {
		if files == nil || !request.fileOnly() {
			return ErrProtocol
		}
		return serveFile(ctx, conn, *files, request)
	}
	if (request.Type == fileUpload || request.Type == fileDownload) && files != nil {
		return serveStream(ctx, conn, *files, request)
	}
	if !request.execRequestOnly() || execute == nil {
		return ErrProtocol
	}
	return serveCommand(ctx, conn, execute, *request.Command)
}

func serveCommand(ctx context.Context, conn net.Conn, execute executor, command Command) error {
	if err := command.validate(); err != nil {
		return writeExecResult(conn, Result{ExitCode: -1}, execInvalid)
	}
	var result Result
	var status execStatus
	err := watchOperation(ctx, conn, command.duration(), func(run context.Context) error {
		var err error
		result, status, err = execute(run, command)
		return err
	})
	if err != nil {
		return err
	}
	return writeExecResult(conn, result, status)
}

func serveFile(ctx context.Context, conn net.Conn, files workspaceFiles, request message) error {
	var reply fileMessage
	err := watchOperation(ctx, conn, fileTimeout, func(run context.Context) error {
		var err error
		reply, err = files.run(run, request.Type, request.File)
		return err
	})
	if err != nil {
		return err
	}
	return writeMessage(conn, message{Type: fileReply, Version: Version, File: &reply}, maxRequest)
}

// A second byte or loss of the connection cancels the current operation.
func watchOperation(ctx context.Context, conn net.Conn, duration time.Duration, operation func(context.Context) error) error {
	if err := conn.SetReadDeadline(time.Time{}); err != nil {
		return err
	}
	run, cancel := context.WithTimeout(ctx, duration)
	defer cancel()
	watched := make(chan struct{})
	go func() {
		defer close(watched)
		var extra [1]byte
		// Either a byte or an I/O failure ends the one-request session.
		_, _ = conn.Read(extra[:])
		cancel()
	}()
	err := operation(run)
	deadlineErr := conn.SetReadDeadline(time.Now())
	if deadlineErr != nil {
		deadlineErr = errors.Join(deadlineErr, conn.Close())
	}
	<-watched
	if err := errors.Join(err, deadlineErr); err != nil {
		return err
	}
	return conn.SetWriteDeadline(time.Now().Add(handshakeTimeout))
}

func writeExecResult(conn io.Writer, result Result, status execStatus) error {
	wire := wireResult{Stdout: result.Stdout, Stderr: result.Stderr, ExitCode: &result.ExitCode}
	return writeMessage(conn, message{Type: execReply, Version: Version, Result: &wire, Status: status}, maxReply)
}
