package localapi

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"runner/internal/access"
	"runner/internal/sandbox"
)

const (
	transferTTL   = 90 * time.Second
	transferGrace = 2 * time.Minute
	transferSlots = 16 // <= 640 MiB of live R2 objects with the current stream limit.
)

var (
	errTransferExpired  = errors.New("transfer expired")
	errTransferCapacity = errors.New("transfer capacity exhausted")
	errObjectSize       = errors.New("temporary object size does not match the lease")
)

// Object operations used by the transfer lifecycle. Keys and credentials stay
// inside the supervisor. Tests can supply a controlled object service.
type transferObjects interface {
	signPut(context.Context, string, int64, time.Duration) (string, error)
	signGet(context.Context, string, time.Duration) (string, error)
	get(context.Context, string, int64, io.WriterAt) error
	put(context.Context, string, int64, io.ReadSeeker) error
	remove(context.Context, string) error
}

type transferRequest struct {
	Direction string `json:"direction"`
	Path      string `json:"path"`
	Size      int64  `json:"size,omitempty"`
	Digest    string `json:"sha256,omitempty"`
}

type transferReply struct {
	ID      string    `json:"id"`
	URL     string    `json:"url,omitempty"`
	Size    int64     `json:"size"`
	Digest  string    `json:"sha256"`
	Expires time.Time `json:"expires_at"`
}

type transferState uint8

const (
	transferReserved transferState = iota
	transferWorking
	transferReady
	transferDone
)

type transfer struct {
	input     transferRequest
	reply     transferReply
	owner     string
	sandbox   string
	key       string
	instance  session
	state     transferState
	stop      context.CancelFunc
	canceled  bool
	cleaned   bool
	result    error
	holdUntil time.Time
}

// transfers owns one bounded set of leases and one cleanup loop. Private,
// durable marker files keep reservations charged across supervisor restarts;
// the signed URLs and user paths only live in memory.
type transfers struct {
	mu      sync.Mutex
	items   map[string]*transfer
	dir     string
	objects transferObjects
	logger  *slog.Logger
	blocked bool
}

func openTransfers(dir string, objects transferObjects, logger *slog.Logger) (*transfers, error) {
	if err := os.Mkdir(dir, 0o700); err != nil && !errors.Is(err, os.ErrExist) {
		return nil, err
	}
	if err := checkPrivateDirectory(dir); err != nil {
		return nil, err
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		return nil, err
	}
	if len(entries) > transferSlots {
		return nil, errUnavailable
	}
	leases := &transfers{items: make(map[string]*transfer), dir: dir, objects: objects, logger: logger}
	for _, entry := range entries {
		if !idPattern.MatchString(entry.Name()) || !entry.Type().IsRegular() {
			return nil, errUnavailable
		}
		leases.items[entry.Name()] = &transfer{
			reply: transferReply{ID: entry.Name()}, state: transferDone,
			holdUntil: time.Now().Add(transferTTL + transferGrace),
		}
	}
	return leases, nil
}

func (t *transfers) reserve(ctx context.Context, owner, sandboxID, key string, instance session, input transferRequest) (transferReply, error) {
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.blocked {
		return transferReply{}, errUnavailable
	}
	for _, item := range t.items {
		if item.owner == owner && item.sandbox == sandboxID && item.key == key {
			return item.replay(input)
		}
	}
	if len(t.items) >= transferSlots {
		return transferReply{}, errTransferCapacity
	}
	expires, closing := instance.Status()
	if closing {
		return transferReply{}, errClosed
	}
	now := time.Now()
	expires = minTime(expires, now.Add(transferTTL)).Truncate(time.Second)
	if expires.Sub(now) < time.Second {
		return transferReply{}, errTransferExpired
	}
	id := "j" + strings.ToLower(rand.Text())
	reply := transferReply{ID: id, Size: input.Size, Digest: input.Digest, Expires: expires}
	// Create and sync the marker before giving out a URL. A crash leaves a
	// recoverable reservation even if the client never confirms the PUT.
	if err := t.marker(id); err != nil {
		t.blocked = true
		return transferReply{}, err
	}
	item := &transfer{
		input: input, reply: reply, owner: owner, sandbox: sandboxID, key: key,
		instance: instance, holdUntil: expires.Add(transferGrace),
	}
	t.items[id] = item
	if input.Direction == "upload" && input.Size != 0 {
		url, err := t.objects.signPut(ctx, id, input.Size, time.Until(expires))
		if err != nil {
			item.state, item.result = transferDone, err
			return transferReply{}, err
		}
		item.reply.URL = url
	}
	return item.reply, nil
}

func (item *transfer) replay(input transferRequest) (transferReply, error) {
	if item.input != input {
		return transferReply{}, errConflict
	}
	if item.state == transferDone || item.canceled || !item.live() {
		return transferReply{}, errTransferExpired
	}
	if item.state == transferWorking {
		return transferReply{}, errPending
	}
	return item.reply, nil
}

func (t *transfers) marker(id string) (failure error) {
	root, err := os.OpenRoot(t.dir)
	if err != nil {
		return err
	}
	defer func() { failure = errors.Join(failure, root.Close()) }()
	file, err := root.OpenFile(id, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return err
	}
	dir, err := root.Open(".")
	if err != nil {
		return errors.Join(err, file.Close())
	}
	return errors.Join(file.Sync(), file.Close(), dir.Sync(), dir.Close())
}

func minTime(a, b time.Time) time.Time {
	if a.IsZero() || b.Before(a) {
		return b
	}
	return a
}

func (item *transfer) live() bool {
	if item.instance == nil || !time.Now().Before(item.reply.Expires) {
		return false
	}
	expires, closing := item.instance.Status()
	return !closing && (expires.IsZero() || time.Now().Before(expires))
}

func (t *transfers) claim(ctx context.Context, sandboxID, owner, id, direction string) (context.Context, *transfer, transferReply, error) {
	t.mu.Lock()
	defer t.mu.Unlock()
	item := t.items[id]
	if item == nil || item.owner != owner || item.sandbox != sandboxID || item.input.Direction != direction {
		return nil, nil, transferReply{}, errMissing
	}
	if !item.live() || item.canceled {
		return nil, nil, transferReply{}, errTransferExpired
	}
	switch item.state {
	case transferWorking:
		return nil, nil, transferReply{}, errPending
	case transferDone:
		return nil, nil, item.reply, item.result
	case transferReady:
		return nil, nil, item.reply, nil
	case transferReserved:
		run, cancel := context.WithDeadline(ctx, item.reply.Expires)
		item.state, item.stop = transferWorking, cancel
		return run, item, transferReply{}, nil
	}
	return nil, nil, transferReply{}, errUnavailable
}

func (t *transfers) finish(item *transfer, reply transferReply, err error, download bool) error {
	t.mu.Lock()
	defer t.mu.Unlock()
	item.stop()
	item.stop = nil
	item.state = transferDone
	if download && err == nil {
		if item.canceled || !item.live() {
			err = errTransferExpired
		} else {
			item.state, item.reply = transferReady, reply
		}
	}
	item.result = err
	return err
}

func (t *transfers) invalidateSandbox(id string) {
	t.mu.Lock()
	defer t.mu.Unlock()
	for _, item := range t.items {
		if item.sandbox == id {
			item.invalidate()
		}
	}
}

func (t *transfers) cancel(sandboxID, owner, id string, allowed func(access.Scope) bool) bool {
	t.mu.Lock()
	defer t.mu.Unlock()
	item := t.items[id]
	if item == nil || item.owner != owner || item.sandbox != sandboxID {
		return true
	}
	scope := access.ScopeSandboxFilesRead
	if item.input.Direction == "upload" {
		scope = access.ScopeSandboxFilesWrite
	}
	if !allowed(scope) {
		return false
	}
	item.invalidate()
	return true
}

func (item *transfer) invalidate() {
	item.canceled = true
	if item.stop != nil {
		item.stop()
		return
	}
	item.state = transferDone
}

// Janitor checks TTL/stop and deletes terminal objects promptly. It deletes
// them once more after the signed PUT and the in-flight grace have expired.
func (t *transfers) sweep(ctx context.Context, force bool) {
	t.mu.Lock()
	var work []string
	for id, item := range t.items {
		if force || !item.live() {
			item.invalidate()
		}
		if item.state == transferDone && (!item.cleaned || time.Now().After(item.holdUntil)) {
			work = append(work, id)
		}
	}
	t.mu.Unlock()
	for _, id := range work {
		run, cancel := context.WithTimeout(ctx, 4*time.Second)
		err := t.objects.remove(run, id)
		cancel()
		if err == nil {
			t.mu.Lock()
			item := t.items[id]
			item.cleaned = true
			if time.Now().After(item.holdUntil) {
				err = os.Remove(filepath.Join(t.dir, id))
				if err == nil {
					delete(t.items, id)
				}
			}
			t.mu.Unlock()
		}
		if err != nil {
			t.logger.WarnContext(ctx, "temporary transfer cleanup pending")
		}
	}
}

func (t *transfers) cleanup(ctx context.Context) {
	t.sweep(ctx, false)
	ticker := time.NewTicker(2 * time.Second)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			t.sweep(ctx, false)
		}
	}
}

// An unlinked scratch file stays charged to its transfer and the OS reclaims
// it even if the supervisor crashes. Nothing is made visible in the guest
// until the exact imported bytes have been checked.
func (t *transfers) scratch() (*os.File, error) {
	f, err := os.CreateTemp(filepath.Dir(t.dir), ".r2-stage-")
	if err != nil {
		return nil, err
	}
	if err := os.Remove(f.Name()); err != nil {
		return nil, errors.Join(err, f.Close())
	}
	return f, nil
}

func (t *transfers) importFile(ctx context.Context, item *transfer) (failure error) {
	if item.input.Size == 0 {
		return item.instance.Upload(ctx, item.input.Path, strings.NewReader(""))
	}
	start := time.Now()
	f, err := t.scratch()
	if err != nil {
		return err
	}
	defer func() {
		if err := f.Close(); err != nil {
			if failure != nil {
				failure = errors.Join(failure, err)
			} else {
				t.logger.WarnContext(ctx, "guest import committed with scratch cleanup failure")
			}
		}
	}()
	if err := t.objects.get(ctx, item.reply.ID, item.input.Size, f); err != nil {
		if errors.Is(err, errObjectSize) {
			return sandbox.ErrFileIntegrity
		}
		return err
	}
	digest := sha256.New()
	n, err := io.Copy(digest, io.LimitReader(f, item.input.Size+1))
	if err != nil {
		return err
	}
	if n != item.input.Size || hex.EncodeToString(digest.Sum(nil)) != item.input.Digest {
		return sandbox.ErrFileIntegrity
	}
	t.logger.InfoContext(ctx, "verified temporary transfer", "operation", "r2_read", "duration_ms", time.Since(start).Milliseconds(), "bytes", n)
	if _, err := f.Seek(0, io.SeekStart); err != nil {
		return err
	}
	start = time.Now()
	if err := item.instance.Upload(ctx, item.input.Path, f); err != nil {
		return err
	}
	t.logger.InfoContext(ctx, "verified temporary transfer", "operation", "guest_import", "duration_ms", time.Since(start).Milliseconds(), "bytes", n)
	return nil
}

func (t *transfers) exportFile(ctx context.Context, item *transfer) (reply transferReply, failure error) {
	f, err := t.scratch()
	if err != nil {
		return reply, err
	}
	defer func() { failure = errors.Join(failure, f.Close()) }()
	digest := sha256.New()
	start := time.Now()
	if err := item.instance.Download(ctx, item.input.Path, io.MultiWriter(f, digest)); err != nil {
		return reply, err
	}
	bytes, err := f.Seek(0, io.SeekCurrent)
	if err != nil {
		return reply, err
	}
	t.logger.InfoContext(ctx, "verified temporary transfer", "operation", "guest_export", "duration_ms", time.Since(start).Milliseconds(), "bytes", bytes)
	if _, err := f.Seek(0, io.SeekStart); err != nil {
		return reply, err
	}
	start = time.Now()
	if err := t.objects.put(ctx, item.reply.ID, bytes, f); err != nil {
		return reply, err
	}
	t.logger.InfoContext(ctx, "verified temporary transfer", "operation", "r2_write", "duration_ms", time.Since(start).Milliseconds(), "bytes", bytes)
	remaining := time.Until(item.reply.Expires)
	if remaining < time.Second {
		return reply, errTransferExpired
	}
	url, err := t.objects.signGet(ctx, item.reply.ID, remaining)
	if err != nil {
		return reply, err
	}
	return transferReply{
		ID: item.reply.ID, URL: url, Size: bytes,
		Digest: hex.EncodeToString(digest.Sum(nil)), Expires: item.reply.Expires,
	}, nil
}
