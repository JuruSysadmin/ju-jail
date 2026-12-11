package guest

import (
	"context"
	"crypto/sha256"
	"encoding/binary"
	"errors"
	"io"
	"time"
)

const (
	MaxStreamBytes = 40 << 20
	WorkspaceBytes = 96 << 20
	streamChunk    = 64 << 10
	streamTimeout  = 120 * time.Second
)

type streamTotals struct {
	bytes uint64
	sum   [sha256.Size]byte
}

// streamLocalError distinguishes caller-controlled I/O from the connection.
type streamLocalError struct{ error }

func (e streamLocalError) Unwrap() error { return e.error }

type streamWriterFunc func([]byte) (int, error)

func (write streamWriterFunc) Write(p []byte) (int, error) { return write(p) }

func checkedStreamWriter(ctx context.Context, destination io.Writer) streamWriterFunc {
	return streamWriterFunc(func(p []byte) (int, error) {
		if err := ctx.Err(); err != nil {
			return 0, err
		}
		return destination.Write(p)
	})
}

// sendStreamBody leaves the commit marker unsent on source or wire failure.
func sendStreamBody(ctx context.Context, wire io.Writer, source io.Reader) (total streamTotals, err error) {
	hash := sha256.New()
	defer func() { hash.Sum(total.sum[:0]) }()
	buffer := make([]byte, streamChunk)
	var emptyReads int
	for ctx.Err() == nil {
		// One extra byte detects an oversized source without sending it.
		window := buffer[:min(streamChunk, MaxStreamBytes-total.bytes+1)]
		n, readErr := source.Read(window)
		if n < 0 || n > len(window) {
			return total, streamLocalError{ErrFileIO}
		}
		if ctx.Err() != nil {
			break
		}
		if total.bytes+uint64(n) > MaxStreamBytes {
			return total, streamLocalError{ErrFileLimit}
		}
		if n > 0 {
			emptyReads = 0
			if err := writeStreamChunk(wire, buffer[:n]); err != nil {
				return total, err
			}
			hash.Write(buffer[:n])
			total.bytes += uint64(n)
		}
		switch {
		case readErr == io.EOF:
			return total, nil
		case readErr != nil:
			return total, streamLocalError{readErr}
		case n == 0:
			emptyReads++
			if emptyReads == 100 {
				return total, streamLocalError{io.ErrNoProgress}
			}
		}
	}
	return total, ctx.Err()
}

func writeStreamChunk(wire io.Writer, chunk []byte) error {
	var frame [4]byte
	binary.BigEndian.PutUint32(frame[:], uint32(len(chunk))) // #nosec G115 -- chunks come from the bounded transfer buffer.
	if err := writeAll(wire, frame[:]); err != nil {
		return err
	}
	return writeAll(wire, chunk)
}

func finishStream(wire io.Writer, total streamTotals) error {
	var terminal [4 + 8 + sha256.Size]byte
	binary.BigEndian.PutUint64(terminal[4:12], total.bytes)
	copy(terminal[12:], total.sum[:])
	return writeAll(wire, terminal[:])
}

func receiveStream(ctx context.Context, wire io.Reader, destination io.Writer) error {
	destination = checkedStreamWriter(ctx, destination)
	hash := sha256.New()
	buffer := make([]byte, streamChunk)
	var total uint64
	var frame [4]byte
	for ctx.Err() == nil {
		if _, err := io.ReadFull(wire, frame[:]); err != nil {
			return err
		}
		length := binary.BigEndian.Uint32(frame[:])
		if length == 0 {
			var sum [sha256.Size]byte
			hash.Sum(sum[:0])
			return errors.Join(verifyStreamTrailer(wire, streamTotals{bytes: total, sum: sum}), ctx.Err())
		}
		if length > streamChunk {
			return ErrProtocol
		}
		total += uint64(length)
		if total > MaxStreamBytes {
			return ErrFileLimit
		}
		chunk := buffer[:length]
		if _, err := io.ReadFull(wire, chunk); err != nil {
			return err
		}
		if err := writeAll(destination, chunk); err != nil {
			return streamLocalError{err}
		}
		hash.Write(chunk)
	}
	return ctx.Err()
}

func verifyStreamTrailer(wire io.Reader, total streamTotals) error {
	var terminal [8 + sha256.Size]byte
	if _, err := io.ReadFull(wire, terminal[:]); err != nil {
		return err
	}
	if binary.BigEndian.Uint64(terminal[:8]) != total.bytes || [sha256.Size]byte(terminal[8:]) != total.sum {
		return ErrFileIntegrity
	}
	return nil
}

func localStreamError(err error) (error, bool) {
	var local streamLocalError
	if errors.As(err, &local) {
		return local.error, true
	}
	return nil, false
}
