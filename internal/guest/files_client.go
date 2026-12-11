package guest

import (
	"context"
	"errors"
	"net"
	"time"
)

func ReadFile(ctx context.Context, socket, name string) ([]byte, error) {
	return transferFile(ctx, socket, fileRead, fileMessage{Path: name})
}

func WriteFile(ctx context.Context, socket, name string, data []byte) error {
	if len(data) > MaxFileBytes {
		return ErrFileLimit
	}
	if data == nil {
		data = []byte{}
	}
	_, err := transferFile(ctx, socket, fileWrite, fileMessage{Path: name, Data: &data})
	return err
}

func transferFile(ctx context.Context, socket string, op messageType, file fileMessage) ([]byte, error) {
	if err := validateFilePath(file.Path); err != nil {
		return nil, err
	}
	frame, err := encodeMessage(message{Type: op, Version: Version, File: &file}, maxRequest)
	if err != nil {
		return nil, err
	}
	ctx, cancel := context.WithTimeout(ctx, fileTimeout+2*handshakeTimeout)
	defer cancel()
	conn, err := dialOperation(ctx, socket)
	if err != nil {
		return nil, errors.Join(ErrTransport, ctx.Err(), err)
	}
	return fileConnection(ctx, conn, op, frame)
}

func fileConnection(ctx context.Context, conn net.Conn, op messageType, frame []byte) ([]byte, error) {
	var reply *fileMessage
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
		wire, err := readMessage(reader, maxRequest)
		if err != nil {
			return err
		}
		reply, err = parseFileReply(wire, op)
		return err
	})
	if reply != nil {
		if reply.Data != nil {
			return *reply.Data, nil
		}
		return nil, reply.Status.err()
	}
	if submitted && op == fileWrite {
		err = errors.Join(ErrOutcomeUnknown, err)
	}
	if deadline, ok := ctx.Deadline(); ok && !time.Now().Before(deadline) {
		err = errors.Join(context.DeadlineExceeded, err)
	}
	return nil, errors.Join(ErrTransport, err)
}

func parseFileReply(m message, op messageType) (*fileMessage, error) {
	if m.Version != Version || m.Type == incompatible {
		return nil, ErrVersion
	}
	if m.Type != fileReply || !m.fileOnly() || m.File.Path != "" || errors.Is(m.File.Status.err(), ErrProtocol) {
		return nil, ErrProtocol
	}
	expectsData := op == fileRead && m.File.Status == fileOK
	if (m.File.Data != nil) != expectsData || (expectsData && len(*m.File.Data) > MaxFileBytes) {
		return nil, ErrProtocol
	}
	return m.File, nil
}
