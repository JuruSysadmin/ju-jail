package guest

import (
	"context"
	"errors"
	"io"
	"net"
	"time"
)

func Upload(ctx context.Context, socket, name string, source io.Reader) error {
	return streamTransfer(ctx, socket, name, fileUpload, source, nil)
}

func Download(ctx context.Context, socket, name string, destination io.Writer) error {
	return streamTransfer(ctx, socket, name, fileDownload, nil, destination)
}

func streamTransfer(ctx context.Context, socket, name string, op messageType, source io.Reader, destination io.Writer) error {
	if err := validateFilePath(name); err != nil {
		return err
	}
	if (op == fileUpload && source == nil) || (op == fileDownload && destination == nil) {
		return ErrFileIO
	}
	ctx, cancel := context.WithTimeout(ctx, streamTimeout)
	defer cancel()
	conn, err := dialOperation(ctx, socket)
	if err != nil {
		return errors.Join(ErrTransport, ctx.Err(), err)
	}
	return streamConnection(ctx, conn, name, op, source, destination)
}

func streamConnection(ctx context.Context, conn net.Conn, name string, op messageType, source io.Reader, destination io.Writer) error {
	var reply *fileMessage
	mayCommit := false
	err := exchange(ctx, conn, func() error {
		reader, err := operationReader(ctx, conn)
		if err != nil {
			return err
		}
		request := message{Type: op, Version: Version, File: &fileMessage{Path: name}}
		if err := writeMessage(conn, request, maxRequest); err != nil {
			return err
		}
		if op == fileUpload {
			mayCommit, err = sendUpload(ctx, conn, source)
			if err != nil {
				return err
			}
		} else if err := receiveStream(ctx, reader, destination); err != nil {
			return err
		}
		wire, err := readMessage(reader, maxFrame)
		if err != nil {
			return err
		}
		reply, err = parseFileReply(wire, op)
		return err
	})
	if reply != nil {
		return reply.Status.err()
	}
	return classifyStreamError(ctx, err, mayCommit)
}

func sendUpload(ctx context.Context, wire io.Writer, source io.Reader) (bool, error) {
	total, err := sendStreamBody(ctx, wire, source)
	if err != nil {
		return false, err
	}
	if err := ctx.Err(); err != nil {
		return false, err
	}
	// A write error can arrive after the peer received the trailer.
	return true, finishStream(wire, total)
}

func classifyStreamError(ctx context.Context, err error, mayCommit bool) error {
	if local, ok := localStreamError(err); ok {
		if ctx.Err() != nil {
			return errors.Join(ErrTransport, ctx.Err(), local)
		}
		return local
	}
	if errors.Is(err, ErrFileIntegrity) || errors.Is(err, ErrFileLimit) {
		return err
	}
	if mayCommit {
		err = errors.Join(err, ErrOutcomeUnknown)
	}
	if deadline, ok := ctx.Deadline(); ok && !time.Now().Before(deadline) {
		err = errors.Join(err, context.DeadlineExceeded)
	}
	return errors.Join(ErrTransport, err)
}
