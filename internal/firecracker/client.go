// Package firecracker implements the Runner's Firecracker v1.17.0 API subset.
package firecracker

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"path/filepath"
	"strings"
	"time"
)

const (
	maxResponseBytes = 1 << 20
	apiOrigin        = "http://firecracker.invalid"
)

// Client owns a private HTTP transport for one Unix socket.
type Client struct {
	transport      *http.Transport
	requestTimeout time.Duration
}

// NewClient uses an existing socket path. Request timeout covers dialing and
// response body reads, and the caller's context can impose a shorter deadline.
func NewClient(socketPath string, dialTimeout, requestTimeout time.Duration) (*Client, error) {
	if !filepath.IsAbs(socketPath) || strings.ContainsRune(socketPath, 0) {
		return nil, errors.New("socket path for Firecracker must be an absolute filesystem path")
	}
	if dialTimeout <= 0 || requestTimeout <= 0 {
		return nil, errors.New("dial and request timeouts must be positive")
	}

	dialer := net.Dialer{Timeout: dialTimeout}
	transport := &http.Transport{
		DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
			return dialer.DialContext(ctx, "unix", socketPath)
		},
		MaxIdleConns:           1,
		IdleConnTimeout:        30 * time.Second,
		MaxResponseHeaderBytes: 64 << 10,
		DisableCompression:     true,
	}
	return &Client{transport: transport, requestTimeout: requestTimeout}, nil
}

// CloseIdleConnections releases idle sockets. Active requests are controlled
// through their contexts and the request timeout.
func (c *Client) CloseIdleConnections() {
	c.transport.CloseIdleConnections()
}

func (c *Client) DescribeInstance(ctx context.Context) (InstanceInfo, error) {
	const operation = "describe instance"
	data, err := c.request(ctx, operation, http.MethodGet, "/", http.StatusOK, nil)
	if err != nil {
		return InstanceInfo{}, err
	}

	// Pointers detect missing or null required fields without rejecting "".
	var reply struct {
		AppName    *string        `json:"app_name"`
		ID         *string        `json:"id"`
		State      *InstanceState `json:"state"`
		VMMVersion *string        `json:"vmm_version"`
	}
	if err := json.Unmarshal(data, &reply); err != nil {
		return InstanceInfo{}, fmt.Errorf("%s: %w: %w", operation, ErrInvalidResponse, err)
	}
	if reply.AppName == nil || reply.ID == nil || reply.State == nil || reply.VMMVersion == nil {
		return InstanceInfo{}, fmt.Errorf("%s: %w: missing required instance fields", operation, ErrInvalidResponse)
	}
	switch *reply.State {
	case InstanceNotStarted, InstanceRunning, InstancePaused:
	default:
		return InstanceInfo{}, fmt.Errorf("%s: %w: unexpected instance state %q", operation, ErrInvalidResponse, *reply.State)
	}
	return InstanceInfo{AppName: *reply.AppName, ID: *reply.ID, State: *reply.State, VMMVersion: *reply.VMMVersion}, nil
}

func (c *Client) GetVersion(ctx context.Context) (VersionInfo, error) {
	const operation = "get version"
	data, err := c.request(ctx, operation, http.MethodGet, "/version", http.StatusOK, nil)
	if err != nil {
		return VersionInfo{}, err
	}
	var reply struct {
		Version *string `json:"firecracker_version"`
	}
	if err := json.Unmarshal(data, &reply); err != nil {
		return VersionInfo{}, fmt.Errorf("%s: %w: %w", operation, ErrInvalidResponse, err)
	}
	if reply.Version == nil {
		return VersionInfo{}, fmt.Errorf("%s: %w: missing firecracker_version", operation, ErrInvalidResponse)
	}
	return VersionInfo{FirecrackerVersion: *reply.Version}, nil
}

func (c *Client) ConfigureMachine(ctx context.Context, config MachineConfig) error {
	return mutate(ctx, c, "configure machine", http.MethodPut, "/machine-config", config)
}

func (c *Client) ConfigureBootSource(ctx context.Context, source BootSource) error {
	return mutate(ctx, c, "configure boot source", http.MethodPut, "/boot-source", source)
}

func (c *Client) ConfigureDrive(ctx context.Context, drive Drive) error {
	if !validDriveID(drive.ID) {
		return fmt.Errorf("configure drive: %w", ErrInvalidDriveID)
	}
	return mutate(ctx, c, "configure drive", http.MethodPut, "/drives/"+drive.ID, drive)
}

func validDriveID(id string) bool {
	if id == "" || id == "." || id == ".." {
		return false
	}
	for _, ch := range id {
		allowed := ch >= 'a' && ch <= 'z' || ch >= 'A' && ch <= 'Z' || ch >= '0' && ch <= '9' ||
			ch == '-' || ch == '_' || ch == '.' || ch == '~'
		if !allowed {
			return false
		}
	}
	return true
}

func (c *Client) StartInstance(ctx context.Context) error {
	return mutate(ctx, c, "start instance", http.MethodPut, "/actions", instanceAction{ActionType: "InstanceStart"})
}

func (c *Client) PauseInstance(ctx context.Context) error {
	return mutate(ctx, c, "pause instance", http.MethodPatch, "/vm", vmState{State: "Paused"})
}

func (c *Client) ResumeInstance(ctx context.Context) error {
	return mutate(ctx, c, "resume instance", http.MethodPatch, "/vm", vmState{State: "Resumed"})
}

// mutate shares encoding and transport across the five concrete payload types.
func mutate[T MachineConfig | BootSource | Drive | instanceAction | vmState](ctx context.Context, c *Client, operation, method, path string, payload T) error {
	body, err := json.Marshal(payload)
	if err != nil {
		return fmt.Errorf("%s: encode request: %w", operation, err)
	}
	_, err = c.request(ctx, operation, method, path, http.StatusNoContent, body)
	return err
}

func (c *Client) request(ctx context.Context, operation, method, path string, wantStatus int, body []byte) ([]byte, error) {
	ctx, cancel := context.WithTimeout(ctx, c.requestTimeout)
	defer cancel()
	if err := ctx.Err(); err != nil {
		return nil, fmt.Errorf("%s: %w", operation, err)
	}

	req, err := http.NewRequestWithContext(ctx, method, apiOrigin+path, bytes.NewReader(body))
	if err != nil {
		return nil, fmt.Errorf("%s: build request: %w", operation, err)
	}
	req.Header.Set("Accept", "application/json")
	if len(body) != 0 {
		req.Header.Set("Content-Type", "application/json")
		// Suppress transport replay, including stale keep-alive connections.
		req.GetBody = nil
	}
	// RoundTrip sends one HTTP exchange and does not follow redirects.
	resp, err := c.transport.RoundTrip(req)
	if err != nil {
		var dialErr *net.OpError
		isDialError := errors.As(err, &dialErr) && dialErr.Op == "dial"
		if len(body) != 0 && !isDialError {
			err = fmt.Errorf("%w: %w", ErrOutcomeUnknown, err)
		}
		return nil, fmt.Errorf("%s: %w", operation, err)
	}

	data, readErr := io.ReadAll(io.LimitReader(resp.Body, maxResponseBytes+1))
	err = errors.Join(readErr, resp.Body.Close())
	if len(data) > maxResponseBytes {
		err = errors.Join(err, ErrResponseTooLarge)
	}
	if resp.StatusCode != wantStatus {
		return nil, unexpectedStatus(operation, resp.StatusCode, data, err)
	}
	if err != nil {
		return nil, fmt.Errorf("%s: read response: %w", operation, err)
	}
	return data, nil
}

func unexpectedStatus(operation string, status int, data []byte, cause error) error {
	apiErr := &HTTPError{Operation: operation, StatusCode: status, Cause: cause}
	if status >= 200 && status < 300 {
		apiErr.Cause = errors.Join(cause, ErrInvalidResponse)
	} else if cause == nil && len(data) != 0 {
		var fault struct {
			Message string `json:"fault_message"`
		}
		if err := json.Unmarshal(data, &fault); err != nil {
			apiErr.Cause = fmt.Errorf("%w: %w", ErrInvalidResponse, err)
		} else {
			apiErr.FaultMessage = fault.Message
		}
	}
	return apiErr
}
