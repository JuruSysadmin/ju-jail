// Package firecracker implements the Runner's Firecracker v1.17.0 API subset.
//
// A Client is safe for concurrent use: the underlying http.Transport
// serializes access to its connection pool. Concurrent mutations against the
// same microVM are not serialized by the client, and the Firecracker API
// server processes requests sequentially; coordinating mutations per
// instance is the consumer's responsibility (the future VM Manager).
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
	if err := validateMachineConfig(config); err != nil {
		return fmt.Errorf("configure machine: %w", err)
	}
	return mutate(ctx, c, "configure machine", http.MethodPut, "/machine-config", config)
}

// Named string types still admit arbitrary values, so enum fields are
// validated against the Swagger sets before any request reaches the socket.
func validateMachineConfig(config MachineConfig) error {
	if config.CPUTemplate != nil {
		switch *config.CPUTemplate {
		case CPUTemplateC3, CPUTemplateT2, CPUTemplateT2S, CPUTemplateT2CL, CPUTemplateT2A:
		default:
			return fmt.Errorf("%w: cpu_template %q", ErrInvalidValue, *config.CPUTemplate)
		}
	}
	if config.HugePages != nil {
		switch *config.HugePages {
		case HugePagesNone, HugePagesTransparent, HugePages2M:
		default:
			return fmt.Errorf("%w: huge_pages %q", ErrInvalidValue, *config.HugePages)
		}
	}
	return nil
}

func (c *Client) ConfigureBootSource(ctx context.Context, source BootSource) error {
	return mutate(ctx, c, "configure boot source", http.MethodPut, "/boot-source", source)
}

// ConfigureVsock creates the virtio-vsock device before InstanceStart.
func (c *Client) ConfigureVsock(ctx context.Context, cfg VsockConfig) error {
	if cfg.GuestCID < 3 || cfg.GuestCID == ^uint32(0) || !filepath.IsAbs(cfg.UDSPath) ||
		filepath.Clean(cfg.UDSPath) != cfg.UDSPath || strings.ContainsRune(cfg.UDSPath, 0) {
		return fmt.Errorf("configure vsock: %w", ErrInvalidValue)
	}
	return mutate(ctx, c, "configure vsock", http.MethodPut, "/vsock", cfg)
}

// ConfigureNetwork attaches the virtio-net device before InstanceStart.
func (c *Client) ConfigureNetwork(ctx context.Context, cfg NetworkInterface) error {
	mac, err := net.ParseMAC(cfg.GuestMAC)
	if !validDriveID(cfg.ID) || !validDriveID(cfg.HostDev) || len(cfg.HostDev) >= 16 ||
		err != nil || len(mac) != 6 || mac[0]&1 != 0 {
		return fmt.Errorf("configure network: %w", ErrInvalidValue)
	}
	return mutate(ctx, c, "configure network", http.MethodPut, "/network-interfaces/"+cfg.ID, cfg)
}

func (c *Client) ConfigureDrive(ctx context.Context, drive Drive) error {
	if !validDriveID(drive.ID) {
		return fmt.Errorf("configure drive: %w", ErrInvalidDriveID)
	}
	if err := validateDrive(drive); err != nil {
		return fmt.Errorf("configure drive: %w", err)
	}
	return mutate(ctx, c, "configure drive", http.MethodPut, "/drives/"+drive.ID, drive)
}

func validateDrive(drive Drive) error {
	if drive.CacheType != nil {
		switch *drive.CacheType {
		case CacheTypeUnsafe, CacheTypeWriteback:
		default:
			return fmt.Errorf("%w: cache_type %q", ErrInvalidValue, *drive.CacheType)
		}
	}
	if drive.IOEngine != nil {
		switch *drive.IOEngine {
		case IOEngineSync, IOEngineAsync:
		default:
			return fmt.Errorf("%w: io_engine %q", ErrInvalidValue, *drive.IOEngine)
		}
	}
	return nil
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
	return mutate(ctx, c, "start instance", http.MethodPut, "/actions", instanceAction{ActionType: instanceActionStart})
}

// SendCtrlAltDel asks the guest to shut down; it does not stop the VMM process.
func (c *Client) SendCtrlAltDel(ctx context.Context) error {
	return mutate(ctx, c, "send ctrl-alt-del", http.MethodPut, "/actions", instanceAction{ActionType: instanceActionSendCtrlAltDel})
}

func (c *Client) PauseInstance(ctx context.Context) error {
	return mutate(ctx, c, "pause instance", http.MethodPatch, "/vm", vmState{State: vmStatePaused})
}

func (c *Client) ResumeInstance(ctx context.Context) error {
	return mutate(ctx, c, "resume instance", http.MethodPatch, "/vm", vmState{State: vmStateResumed})
}

// mutate shares JSON encoding and the 204-expecting request across the five
// concrete payloads. The type union keeps every payload concrete (no any)
// while avoiding five copies of the same logic; it is a closed set inside
// this package, not an extension point — a new payload joins explicitly.
func mutate[T MachineConfig | BootSource | Drive | VsockConfig | NetworkInterface | instanceAction | vmState](ctx context.Context, c *Client, operation, method, path string, payload T) error {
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
