package sandbox

import (
	"context"
	"errors"
	"io"

	"runner/internal/guest"
)

const (
	// WorkspaceDir can be passed as Command.Dir to access transferred files.
	WorkspaceDir = guest.WorkspaceDir
	// MaxFileBytes bounds the contents of each read or write.
	MaxFileBytes = guest.MaxFileBytes
	// MaxStreamBytes bounds Upload and Download.
	MaxStreamBytes = guest.MaxStreamBytes
)

var (
	ErrFilesUnavailable     = errors.New("sandbox guest image does not support file operations")
	ErrStreamingUnavailable = errors.New("sandbox guest image does not support streaming file operations")
	ErrFilePath             = guest.ErrFilePath
	ErrFileType             = guest.ErrFileType
	ErrFileLimit            = guest.ErrFileLimit
	ErrFileNoSpace          = guest.ErrFileNoSpace
	ErrFileIO               = guest.ErrFileIO
	ErrFileIntegrity        = guest.ErrFileIntegrity
	ErrFileChanged          = guest.ErrFileChanged
	ErrGuestProtocol        = guest.ErrProtocol
)

// ReadFile reads up to MaxFileBytes from a workspace-relative regular file.
func (s *Sandbox) ReadFile(ctx context.Context, name string) ([]byte, error) {
	var data []byte
	err := s.withGuestOperation(ctx, s.fileAvailability(), func(run context.Context) error {
		var err error
		data, err = guest.ReadFile(run, s.execSocket, name)
		return err
	})
	return data, err
}

// WriteFile atomically publishes data at a workspace-relative path whose
// parent already exists. A lost reply can leave the outcome indeterminate.
func (s *Sandbox) WriteFile(ctx context.Context, name string, data []byte) error {
	return s.withGuestOperation(ctx, s.fileAvailability(), func(run context.Context) error {
		return guest.WriteFile(run, s.execSocket, name, data)
	})
}

func (s *Sandbox) fileAvailability() error {
	if !s.guestFiles {
		return ErrFilesUnavailable
	}
	return nil
}

// Upload atomically replaces a workspace file after confirming its size and
// digest. It never retries. A lost commit reply may return ErrOutcomeUnknown.
// Cancellation interrupts the connection, but cannot interrupt source.Read.
func (s *Sandbox) Upload(ctx context.Context, name string, source io.Reader) error {
	return s.withGuestOperation(ctx, s.streamAvailability(), func(run context.Context) error {
		return guest.Upload(run, s.execSocket, name, source)
	})
}

// Download writes a workspace file incrementally and verifies size and digest.
// On error the writer may contain partial or unverified data. Downloads do not
// provide snapshots. Cancellation cannot interrupt destination.Write.
func (s *Sandbox) Download(ctx context.Context, name string, destination io.Writer) error {
	return s.withGuestOperation(ctx, s.streamAvailability(), func(run context.Context) error {
		return guest.Download(run, s.execSocket, name, destination)
	})
}

func (s *Sandbox) streamAvailability() error {
	if !s.guestStreams {
		return ErrStreamingUnavailable
	}
	return nil
}
