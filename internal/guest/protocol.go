// Package guest implements the bounded, versioned readiness handshake.
package guest

import (
	"context"
	"encoding/binary"
	"encoding/json/v2"
	"errors"
	"fmt"
	"io"
	"net"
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
	ErrProtocol    = errors.New("invalid guest handshake")
)

type messageType string

const (
	hello        messageType = "hello"
	helloAck     messageType = "hello_ack"
	incompatible messageType = "incompatible_version"
)

type message struct {
	Type    messageType `json:"type"`
	Version uint16      `json:"version"`
}

func readMessage(r io.Reader) (message, error) {
	var header [4]byte
	if _, err := io.ReadFull(r, header[:]); err != nil {
		return message{}, err
	}
	size := binary.BigEndian.Uint32(header[:])
	if size == 0 || size > maxFrame {
		return message{}, fmt.Errorf("%w: invalid frame size", ErrProtocol)
	}
	payload := make([]byte, size)
	if _, err := io.ReadFull(r, payload); err != nil {
		return message{}, err
	}
	var m message
	if err := json.Unmarshal(payload, &m, json.RejectUnknownMembers(true)); err != nil {
		// Decoder errors may contain bytes provided by the peer.
		return message{}, fmt.Errorf("%w: malformed frame", ErrProtocol)
	}
	if m.Version == 0 {
		return message{}, fmt.Errorf("%w: missing version", ErrProtocol)
	}
	return m, nil
}

func writeMessage(w io.Writer, m message) error {
	data, err := json.Marshal(m)
	if err != nil {
		return fmt.Errorf("encode guest handshake: %w", err)
	}
	length := len(data)
	if length < 1 || length > maxFrame {
		return fmt.Errorf("%w: invalid outgoing frame size", ErrProtocol)
	}
	frame := make([]byte, 4, 4+length)
	binary.BigEndian.PutUint32(frame, uint32(length))
	return writeAll(w, append(frame, data...))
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
func exchange(ctx context.Context, conn net.Conn, handshake func() error) (err error) {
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
	return handshake()
}
