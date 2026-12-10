package firecracker

import (
	"errors"
	"fmt"
)

var (
	ErrInvalidDriveID   = errors.New("invalid drive ID")
	ErrInvalidResponse  = errors.New("invalid Firecracker response")
	ErrResponseTooLarge = errors.New("response from Firecracker exceeds body limit")
	ErrOutcomeUnknown   = errors.New("mutation outcome is unknown")
	ErrInvalidValue     = errors.New("invalid Firecracker field value")
)

// HTTPError preserves the API fault separately from the printable error.
type HTTPError struct {
	Operation    string
	StatusCode   int
	FaultMessage string
	Cause        error
}

func (e *HTTPError) Error() string {
	if e.Cause != nil {
		return fmt.Sprintf("%s: HTTP %d: %v", e.Operation, e.StatusCode, e.Cause)
	}
	return fmt.Sprintf("%s: HTTP %d", e.Operation, e.StatusCode)
}

func (e *HTTPError) Unwrap() error { return e.Cause }
