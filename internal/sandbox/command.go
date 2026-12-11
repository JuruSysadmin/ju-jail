package sandbox

import (
	"errors"

	"runner/internal/guest"
)

// Command describes a bounded executable invocation in the guest.
type Command = guest.Command

// EnvVar is a permitted override of the guest environment.
type EnvVar = guest.EnvVar

// Result contains separate stdout, stderr and the confirmed exit status.
type Result = guest.Result

var (
	ErrExecUnavailable = errors.New("sandbox guest image does not support execution")
	ErrExecBusy        = errors.New("sandbox already has an active execution")
	ErrSandboxClosed   = errors.New("sandbox is closing or has exited")

	ErrInvalidCommand       = guest.ErrInvalidCommand
	ErrExecutableNotFound   = guest.ErrExecutableNotFound
	ErrCommandStart         = guest.ErrCommandStart
	ErrCommandTimeout       = guest.ErrCommandTimeout
	ErrOutputLimit          = guest.ErrOutputLimit
	ErrTransport            = guest.ErrTransport
	ErrOutcomeUnknown       = guest.ErrOutcomeUnknown
	ErrGuestProtocolVersion = guest.ErrVersion
)
