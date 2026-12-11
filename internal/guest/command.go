package guest

import (
	"context"
	"errors"
	"fmt"
	"path"
	"strings"
	"time"
	"unicode/utf8"
)

const (
	maxRequest     = 32 << 10
	maxReply       = 256 << 10
	maxOutput      = 64 << 10
	maxArguments   = 64
	maxValue       = 4 << 10
	maxDuration    = 30 * time.Second
	cleanupTimeout = 2 * time.Second
)

// Command describes an executable and its arguments inside the guest.
// Dir defaults to /. A zero Timeout selects the guest maximum (30 s).
// Env overrides only LANG, LC_ALL, TERM and TZ. Entries must be unique.
type Command struct {
	Path    string        `json:"path"`
	Args    []string      `json:"args,omitempty"`
	Dir     string        `json:"dir,omitempty"`
	Env     []EnvVar      `json:"env,omitempty"`
	Timeout time.Duration `json:"timeout_ns,omitzero"`
}

// EnvVar is one permitted guest environment override.
type EnvVar struct {
	Name  string `json:"name"`
	Value string `json:"value"`
}

// Result contains separate byte streams. ExitCode is -1 when there is no
// confirmed exit status. A signaled process has status 128 plus its signal.
type Result struct {
	Stdout   []byte `json:"stdout,omitempty"`
	Stderr   []byte `json:"stderr,omitempty"`
	ExitCode int    `json:"exit_code"`
}

var (
	ErrInvalidCommand     = errors.New("invalid guest command")
	ErrExecutableNotFound = errors.New("guest executable not found")
	ErrCommandStart       = errors.New("guest command could not start")
	ErrCommandTimeout     = fmt.Errorf("guest command timed out: %w", context.DeadlineExceeded)
	ErrOutputLimit        = errors.New("guest command exceeded output limit")
	ErrTransport          = errors.New("guest execution transport failed")
	ErrOutcomeUnknown     = errors.New("guest execution outcome is indeterminate")
)

func (c Command) duration() time.Duration {
	if c.Timeout == 0 {
		return maxDuration
	}
	return c.Timeout
}

func (c Command) validate() error {
	if !absolutePath(c.Path) || c.Dir != "" && !absolutePath(c.Dir) {
		return fmt.Errorf("%w: executable and working directory must be canonical absolute guest paths", ErrInvalidCommand)
	}
	if c.Timeout < 0 || c.Timeout > maxDuration || len(c.Args) > maxArguments || len(c.Env) > 4 {
		return fmt.Errorf("%w: duration, argument count or environment count out of bounds", ErrInvalidCommand)
	}
	size := len(c.Path) + len(c.Dir)
	for _, arg := range c.Args {
		if !validValue(arg) {
			return fmt.Errorf("%w: invalid argument", ErrInvalidCommand)
		}
		size += len(arg)
	}
	seen := make(map[string]bool, len(c.Env))
	for _, env := range c.Env {
		if !allowedEnv(env.Name) || seen[env.Name] || !validValue(env.Value) {
			return fmt.Errorf("%w: invalid environment entry", ErrInvalidCommand)
		}
		seen[env.Name] = true
		size += len(env.Value)
	}
	if size > maxRequest {
		return fmt.Errorf("%w: command exceeds request limit", ErrInvalidCommand)
	}
	return nil
}

func allowedEnv(name string) bool {
	switch name {
	case "LANG", "LC_ALL", "TERM", "TZ":
		return true
	default:
		return false
	}
}

func absolutePath(value string) bool {
	return validValue(value) && path.IsAbs(value) && path.Clean(value) == value
}

func validValue(value string) bool {
	return len(value) <= maxValue && utf8.ValidString(value) && !strings.ContainsRune(value, 0)
}
