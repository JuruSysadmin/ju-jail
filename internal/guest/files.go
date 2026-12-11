package guest

import (
	"context"
	"errors"
	"io/fs"
	"strings"
	"time"
)

const (
	// WorkspaceDir is the guest working directory available to Exec workloads.
	WorkspaceDir = "/run/ju-jail-files/workspace"
	// MaxFileBytes is the decoded size limit for one file exchange.
	MaxFileBytes = 16 << 10
	maxFilePath  = 1024
	fileTimeout  = 5 * time.Second
)

var (
	ErrFilePath      = errors.New("invalid guest workspace path")
	ErrFileType      = errors.New("guest workspace entry is not a single-link regular file")
	ErrFileLimit     = errors.New("guest file exceeds transfer limit")
	ErrFileNoSpace   = errors.New("guest workspace is full")
	ErrFileIO        = errors.New("guest workspace I/O failed")
	ErrFileIntegrity = errors.New("guest file size or SHA-256 mismatch")
	ErrFileChanged   = errors.New("guest file changed during download")
)

type fileMessage struct {
	Path   string     `json:"path,omitempty"`
	Data   *[]byte    `json:"data,omitzero"`
	Status fileStatus `json:"status,omitempty"`
}

func validateFilePath(name string) error {
	if len(name) > maxFilePath || name == "." || !fs.ValidPath(name) || strings.ContainsRune(name, 0) {
		return ErrFilePath
	}
	for component := range strings.SplitSeq(name, "/") {
		if len(component) > 255 {
			return ErrFilePath
		}
	}
	return nil
}

type fileStatus string

const (
	fileOK         fileStatus = "ok"
	filePath       fileStatus = "invalid_path"
	fileType       fileStatus = "invalid_file_type"
	fileLimit      fileStatus = "file_limit"
	fileMissing    fileStatus = "not_found"
	filePermission fileStatus = "permission_denied"
	fileNoSpace    fileStatus = "no_space"
	fileIO         fileStatus = "io_failed"
	fileIntegrity  fileStatus = "integrity_failed"
	fileChanged    fileStatus = "file_changed"
	fileCanceled   fileStatus = "canceled"
	fileDeadline   fileStatus = "deadline_exceeded"
)

func (s fileStatus) err() error {
	switch s {
	case fileOK:
		return nil
	case filePath:
		return ErrFilePath
	case fileType:
		return ErrFileType
	case fileLimit:
		return ErrFileLimit
	case fileMissing:
		return fs.ErrNotExist
	case filePermission:
		return fs.ErrPermission
	case fileNoSpace:
		return ErrFileNoSpace
	case fileIO:
		return ErrFileIO
	case fileIntegrity:
		return ErrFileIntegrity
	case fileChanged:
		return ErrFileChanged
	case fileCanceled:
		return context.Canceled
	case fileDeadline:
		return context.DeadlineExceeded
	default:
		return ErrProtocol
	}
}

func (m message) fileOnly() bool {
	return m.File != nil && m.Command == nil && m.Result == nil && m.Status == ""
}
