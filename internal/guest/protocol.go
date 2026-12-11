// Package guest implements bounded guest operations over virtio-vsock.
package guest

import (
	"context"
	"encoding/binary"
	legacyjson "encoding/json"
	"encoding/json/v2"
	"errors"
	"fmt"
	"io"
	"net"
	"syscall"
	"time"
)

const (
	Version          = 1
	port             = 4050
	maxFrame         = 1024
	handshakeTimeout = 2 * time.Second
)

var (
	ErrUnavailable = errors.New("guest listener not ready")
	ErrVersion     = errors.New("incompatible guest protocol version")
	ErrProtocol    = errors.New("invalid guest protocol message")
)

type messageType string

const (
	hello        messageType = "hello"
	helloAck     messageType = "hello_ack"
	incompatible messageType = "incompatible_version"
	execRequest  messageType = "exec"
	execReply    messageType = "exec_result"
	fileRead     messageType = "file_read"
	fileWrite    messageType = "file_write"
	fileReply    messageType = "file_result"
	fileUpload   messageType = "file_upload_v1"
	fileDownload messageType = "file_download_v1"
)

type message struct {
	Type    messageType  `json:"type"`
	Version uint16       `json:"version"`
	Command *Command     `json:"command,omitempty"`
	Result  *wireResult  `json:"result,omitempty"`
	Status  execStatus   `json:"status,omitempty"`
	File    *fileMessage `json:"file,omitempty"`
}

func readMessage(r io.Reader, limit uint32) (message, error) {
	var header [4]byte
	if _, err := io.ReadFull(r, header[:]); err != nil {
		return message{}, err
	}
	size := binary.BigEndian.Uint32(header[:])
	if size == 0 || size > limit {
		return message{}, fmt.Errorf("%w: invalid frame size", ErrProtocol)
	}
	payload := make([]byte, size)
	if _, err := io.ReadFull(r, payload); err != nil {
		return message{}, err
	}
	var m message
	if err := json.Unmarshal(payload, &m, json.RejectUnknownMembers(true), legacyjson.FormatDurationAsNano(true)); err != nil {
		// Decoder errors may contain bytes provided by the peer.
		return message{}, fmt.Errorf("%w: malformed frame", ErrProtocol)
	}
	if m.Type == hello && size > maxFrame {
		return message{}, fmt.Errorf("%w: invalid hello frame size", ErrProtocol)
	}
	if m.Version == 0 {
		return message{}, fmt.Errorf("%w: missing version", ErrProtocol)
	}
	return m, nil
}

func writeMessage(w io.Writer, m message, limit int) error {
	frame, err := encodeMessage(m, limit)
	if err != nil {
		return err
	}
	return writeAll(w, frame)
}

func encodeMessage(m message, limit int) ([]byte, error) {
	data, err := json.Marshal(m, legacyjson.FormatDurationAsNano(true))
	if err != nil {
		return nil, fmt.Errorf("%w: cannot encode message", ErrProtocol)
	}
	length := len(data)
	if length < 1 || length > limit || length > maxReply {
		return nil, fmt.Errorf("%w: invalid outgoing frame size", ErrProtocol)
	}
	frame := make([]byte, 4, 4+length)
	binary.BigEndian.PutUint32(frame, uint32(length))
	return append(frame, data...), nil
}

func writeAll(w io.Writer, data []byte) error {
	for len(data) > 0 {
		n, err := w.Write(data)
		if err != nil {
			return err
		}
		if n <= 0 || n > len(data) {
			return io.ErrShortWrite
		}
		data = data[n:]
	}
	return nil
}

// exchange owns the connection until its I/O and cancellation callback finish.
func exchange(ctx context.Context, conn net.Conn, operation func() error) (err error) {
	closed := make(chan error, 1)
	stop := context.AfterFunc(ctx, func() { closed <- conn.Close() })
	defer func() {
		if stop() {
			err = errors.Join(err, conn.Close())
		} else {
			err = errors.Join(err, <-closed)
		}
		if ctx.Err() != nil {
			err = errors.Join(err, ctx.Err())
		}
	}()
	if deadline, ok := ctx.Deadline(); ok {
		if err := conn.SetDeadline(deadline); err != nil {
			return fmt.Errorf("set guest connection deadline: %w", err)
		}
	}
	return operation()
}

type execStatus string

const (
	execOK           execStatus = "exited"
	execInvalid      execStatus = "invalid_command"
	execNotFound     execStatus = "executable_not_found"
	execStart        execStatus = "start_failed"
	execStartPerm    execStatus = "start_not_permitted"
	execStartAccess  execStatus = "start_access_denied"
	execStartBadFD   execStatus = "start_bad_descriptor"
	execStartInvalid execStatus = "start_invalid_operation"
	execStartNoSys   execStatus = "start_unimplemented"
	execStartNotSup  execStatus = "start_unsupported"
	execStartBusy    execStatus = "start_resource_busy"
	execStartAgain   execStatus = "start_resource_limit"
	execTimeout      execStatus = "timed_out"
	execCanceled     execStatus = "canceled"
	execOutput       execStatus = "output_limit"
)

func (s execStatus) err() error {
	switch s {
	case execOK:
		return nil
	case execInvalid:
		return ErrInvalidCommand
	case execNotFound:
		return ErrExecutableNotFound
	case execStart:
		return ErrCommandStart
	case execStartPerm, execStartAccess, execStartBadFD, execStartInvalid, execStartNoSys, execStartNotSup, execStartBusy, execStartAgain:
		return fmt.Errorf("%w: %w", ErrCommandStart, startErrno[s])
	case execTimeout:
		return ErrCommandTimeout
	case execCanceled:
		return context.Canceled
	case execOutput:
		return ErrOutputLimit
	default:
		return ErrProtocol
	}
}

func (m message) execRequestOnly() bool {
	return m.Type == execRequest && m.Command != nil && m.Result == nil && m.Status == "" && m.File == nil
}

func (m message) handshakeOnly() bool {
	return m.Command == nil && m.Result == nil && m.Status == "" && m.File == nil
}

type wireResult struct {
	Stdout   []byte `json:"stdout,omitempty"`
	Stderr   []byte `json:"stderr,omitempty"`
	ExitCode *int   `json:"exit_code"`
}

// Startup replies use a fixed vocabulary and carry no path, argv or raw
// operating system error text from the guest.
var startErrno = map[execStatus]syscall.Errno{
	execStartPerm:    syscall.EPERM,
	execStartAccess:  syscall.EACCES,
	execStartBadFD:   syscall.EBADF,
	execStartInvalid: syscall.EINVAL,
	execStartNoSys:   syscall.ENOSYS,
	execStartNotSup:  syscall.EOPNOTSUPP,
	execStartBusy:    syscall.EBUSY,
	execStartAgain:   syscall.EAGAIN,
}
