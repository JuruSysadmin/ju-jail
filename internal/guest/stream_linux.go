package guest

import (
	"context"
	"crypto/sha256"
	"errors"
	"io"
	"net"
	"os"

	"golang.org/x/sys/unix"
)

func serveStream(ctx context.Context, conn net.Conn, files workspaceFiles, request message) error {
	if !request.fileOnly() || request.File.Status != "" || request.File.Data != nil {
		return ErrProtocol
	}
	ctx, cancel := context.WithTimeout(ctx, streamTimeout)
	defer cancel()
	deadline, _ := ctx.Deadline()
	if err := conn.SetDeadline(deadline); err != nil {
		return err
	}

	name := request.File.Path
	status := validateFilePath(name)
	if request.Type == fileUpload {
		status = files.receiveUpload(ctx, conn, name, status)
	} else {
		var err error
		status, err = files.finishDownload(ctx, conn, name, status)
		if err != nil {
			return err
		}
	}
	reply := fileMessage{Status: statusForFile(status)}
	return writeMessage(conn, message{Type: fileReply, Version: Version, File: &reply}, maxFrame)
}

func (w workspaceFiles) finishDownload(ctx context.Context, wire io.Writer, name string, pathErr error) (fileErr, wireErr error) {
	if pathErr != nil {
		return pathErr, finishStream(wire, streamTotals{sum: sha256.Sum256(nil)})
	}
	total, fileErr, wireErr := w.sendDownload(ctx, wire, name)
	if wireErr != nil {
		return fileErr, wireErr
	}
	return fileErr, finishStream(wire, total)
}

// A failed disk write is retained while the bounded body drains. The sender
// can then read a typed ENOSPC result without writing against a closed peer.
type uploadSink struct {
	file *os.File
	err  error
}

func (sink *uploadSink) Write(p []byte) (int, error) {
	if sink.err == nil {
		sink.err = writeAll(sink.file, p)
	}
	return len(p), nil
}

func (w workspaceFiles) receiveUpload(ctx context.Context, wire io.Reader, name string, pathErr error) error {
	if pathErr != nil {
		return errors.Join(receiveStream(ctx, wire, io.Discard), pathErr)
	}
	started := false
	err := w.publish(ctx, name, func(f *os.File) error {
		started = true
		sink := uploadSink{file: f}
		return errors.Join(receiveStream(ctx, wire, &sink), sink.err)
	})
	if !started {
		return errors.Join(receiveStream(ctx, wire, io.Discard), err)
	}
	return err
}

// The inode is pinned and the initial extent is bounded. A metadata check
// detects observable mutation, but concurrent writes are not a snapshot.
func (w workspaceFiles) sendDownload(ctx context.Context, wire io.Writer, name string) (total streamTotals, fileErr, wireErr error) {
	f, before, err := w.openFile(name, MaxStreamBytes)
	if err != nil {
		return streamTotals{sum: sha256.Sum256(nil)}, err, nil
	}
	defer func() { fileErr = errors.Join(fileErr, f.Close()) }()
	total, err = sendStreamBody(ctx, wire, io.LimitReader(f, before.Size))
	if err != nil {
		if local, ok := localStreamError(err); ok {
			return total, local, nil
		}
		return total, nil, err
	}
	var after unix.Stat_t
	if err := unix.Fstat(int(f.Fd()), &after); err != nil {
		return total, err, nil
	}
	// #nosec G115 -- sendStreamBody limits total.bytes to MaxStreamBytes.
	if before.Size != int64(total.bytes) || before.Size != after.Size || before.Mtim != after.Mtim ||
		before.Ctim != after.Ctim || before.Nlink != after.Nlink {
		return total, ErrFileChanged, nil
	}
	return total, nil, nil
}
