package jailer

import (
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"os"
	"strconv"
	"strings"
	"sync"

	"golang.org/x/sys/unix"
)

// The counter is supervisor state for the private base. Instance cleanup
// removes the jail and sockets, but must never reset the counter.
const socketGenerationFile = ".socket-generation"

const (
	generationWidth = 7
	maxGeneration   = 36*36*36*36*36*36*36 - 1
)

var generationMu sync.Mutex

// withSocketGeneration allocates both socket names before constructing clients
// or starting Firecracker. Both basenames fit the legacy API socket budget.
func (c Config) withSocketGeneration() (Config, error) {
	generationMu.Lock()
	defer generationMu.Unlock()
	counter, err := nextSocketGeneration(c.BaseDir)
	if err != nil {
		return Config{}, err
	}
	name := strconv.FormatUint(counter, 36)
	c.socketGeneration = strings.Repeat("0", generationWidth-len(name)) + name
	return c, nil
}

func nextSocketGeneration(base string) (generation uint64, failure error) {
	root, err := os.Open(base) // #nosec G304 -- Start already verified the operator-owned private base.
	if err != nil {
		return 0, err
	}
	defer func() { failure = errors.Join(failure, root.Close()) }()
	fd, err := unix.Openat(int(root.Fd()), socketGenerationFile, unix.O_CREAT|unix.O_RDWR|unix.O_NOFOLLOW|unix.O_CLOEXEC|unix.O_NONBLOCK, 0o600)
	if err != nil {
		return 0, err
	}
	f := os.NewFile(uintptr(fd), socketGenerationFile)
	defer func() { failure = errors.Join(failure, f.Close()) }()
	if err := unix.Flock(int(f.Fd()), unix.LOCK_EX|unix.LOCK_NB); err != nil {
		return 0, fmt.Errorf("lock socket generation state: %w", err)
	}
	// The lock lasts through Sync and is released by Close. O_NONBLOCK
	// prevents opening a stale FIFO from hanging the supervisor.
	var info unix.Stat_t
	if err := unix.Fstat(int(f.Fd()), &info); err != nil {
		return 0, err
	}
	if info.Mode&unix.S_IFMT != unix.S_IFREG || info.Mode&0o7777 != 0o600 ||
		int64(info.Uid) != int64(os.Geteuid()) || info.Nlink != 1 {
		return 0, errors.New("invalid socket generation state file")
	}
	return advanceSocketGeneration(f, info.Size)
}

func advanceSocketGeneration(f *os.File, size int64) (uint64, error) {
	var record [16]byte
	var current uint64
	switch size {
	case 0:
	case int64(len(record)):
		if _, err := io.ReadFull(f, record[:]); err != nil {
			return 0, err
		}
		current = binary.BigEndian.Uint64(record[:8])
		if binary.BigEndian.Uint64(record[8:]) != ^current || current == 0 {
			return 0, errors.New("invalid socket generation record")
		}
	default:
		return 0, errors.New("invalid socket generation record length")
	}
	if current >= maxGeneration {
		return 0, errors.New("socket generation names exhausted")
	}
	// The complement detects a torn update before a later caller could
	// derive a name from it. Return a name only after the update is synced.
	next := current + 1
	binary.BigEndian.PutUint64(record[:8], next)
	binary.BigEndian.PutUint64(record[8:], ^next)
	if _, err := f.WriteAt(record[:], 0); err != nil {
		return 0, err
	}
	if err := f.Sync(); err != nil {
		return 0, err
	}
	return next, nil
}
