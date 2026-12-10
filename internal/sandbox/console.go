package sandbox

import (
	"bytes"
	"context"
	"errors"
	"sync/atomic"
	"time"
)

const (
	statusLine       = "Reached target multi-user.target - Multi-User System."
	legacyStatusLine = "Reached target Multi-User System."
)

// The single exec stdout copier owns this buffer. Only a timestamp crosses
// the channel. Overlong lines are discarded until their newline.
type console struct {
	line     [4096]byte
	length   int
	overflow bool
	observed chan time.Time
	armed    atomic.Bool
}

func (c *console) Write(p []byte) (int, error) {
	if !c.armed.Load() {
		return len(p), nil
	}
	for _, b := range p {
		switch {
		case b == '\n':
			if !c.overflow && userspaceLine(c.line[:c.length]) {
				select {
				case c.observed <- time.Now():
				default:
				}
			}
			c.length, c.overflow = 0, false
		case c.length < len(c.line):
			c.line[c.length] = b
			c.length++
		default:
			c.overflow = true
		}
	}
	return len(p), nil
}

func userspaceLine(line []byte) bool {
	line = bytes.TrimLeft(line, "\r")
	if !bytes.HasPrefix(line, []byte("[  OK  ]")) {
		return false
	}
	status := bytes.TrimSpace(line[len("[  OK  ]"):])
	return bytes.Equal(status, []byte(statusLine)) || bytes.Equal(status, []byte(legacyStatusLine))
}

func awaitUserspace(ctx context.Context, observed <-chan time.Time, exited <-chan struct{}, since time.Time) (time.Duration, error) {
	for {
		select {
		case <-ctx.Done():
			return 0, ctx.Err()
		case <-exited:
			return 0, errors.New("VMM exited before userspace evidence")
		case at := <-observed:
			if !at.Before(since) {
				select {
				case <-exited:
					return 0, errors.New("VMM exited while observing userspace")
				default:
					return at.Sub(since), ctx.Err()
				}
			}
		}
	}
}
