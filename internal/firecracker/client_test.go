//go:build unix

package firecracker

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"os"
	"strings"
	"testing"

	"github.com/google/go-cmp/cmp"
)

func TestDescribeInstance(t *testing.T) {
	client := serveUnix(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		assertRequest(t, r, http.MethodGet, "/", "")
		writeResponse(t, w, http.StatusOK, `{"app_name":"Firecracker","id":"vm-1","state":"Not started","vmm_version":"1.17.0"}`)
	}))

	got, err := client.DescribeInstance(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	want := InstanceInfo{
		AppName:    "Firecracker",
		ID:         "vm-1",
		State:      InstanceNotStarted,
		VMMVersion: "1.17.0",
	}
	if diff := cmp.Diff(want, got); diff != "" {
		t.Errorf("instance (-want +got):\n%s", diff)
	}
}

func TestGetVersion(t *testing.T) {
	client := serveUnix(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		assertRequest(t, r, http.MethodGet, "/version", "")
		writeResponse(t, w, http.StatusOK, `{"firecracker_version":"1.17.0"}`)
	}))

	got, err := client.GetVersion(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if diff := cmp.Diff(VersionInfo{FirecrackerVersion: "1.17.0"}, got); diff != "" {
		t.Errorf("version (-want +got):\n%s", diff)
	}
}

func TestMutations(t *testing.T) {
	disabled := false
	empty := ""
	disk := "/disks/rootfs"
	cpuTemplate := CPUTemplateC3
	hugePages := HugePagesNone
	cacheType := CacheTypeUnsafe
	ioEngine := IOEngineSync
	tests := []struct {
		name   string
		method string
		path   string
		body   string
		call   func(*Client, context.Context) error
	}{
		{
			name:   "machine",
			method: http.MethodPut,
			path:   "/machine-config",
			body:   `{"vcpu_count":2,"mem_size_mib":256,"cpu_template":"C3","smt":false,"huge_pages":"None"}`,
			call: func(c *Client, ctx context.Context) error {
				return c.ConfigureMachine(ctx, MachineConfig{
					VCPUCount:   2,
					MemSizeMiB:  256,
					CPUTemplate: &cpuTemplate,
					SMT:         &disabled,
					HugePages:   &hugePages,
				})
			},
		},
		{
			name:   "boot",
			method: http.MethodPut,
			path:   "/boot-source",
			body:   `{"kernel_image_path":"/vmlinux","boot_args":""}`,
			call: func(c *Client, ctx context.Context) error {
				return c.ConfigureBootSource(ctx, BootSource{KernelImagePath: "/vmlinux", BootArgs: &empty})
			},
		},
		{
			name:   "drive",
			method: http.MethodPut,
			path:   "/drives/data-1",
			body:   `{"drive_id":"data-1","is_root_device":false,"cache_type":"Unsafe","is_read_only":false,"path_on_host":"/disks/rootfs","io_engine":"Sync"}`,
			call: func(c *Client, ctx context.Context) error {
				return c.ConfigureDrive(ctx, Drive{
					ID:         "data-1",
					CacheType:  &cacheType,
					IsReadOnly: &disabled,
					PathOnHost: &disk,
					IOEngine:   &ioEngine,
				})
			},
		},
		{
			name:   "start",
			method: http.MethodPut,
			path:   "/actions",
			body:   `{"action_type":"InstanceStart"}`,
			call:   (*Client).StartInstance,
		},
		{
			name:   "ctrl-alt-del",
			method: http.MethodPut,
			path:   "/actions",
			body:   `{"action_type":"SendCtrlAltDel"}`,
			call:   (*Client).SendCtrlAltDel,
		},
		{
			name:   "pause",
			method: http.MethodPatch,
			path:   "/vm",
			body:   `{"state":"Paused"}`,
			call:   (*Client).PauseInstance,
		},
		{
			name:   "resume",
			method: http.MethodPatch,
			path:   "/vm",
			body:   `{"state":"Resumed"}`,
			call:   (*Client).ResumeInstance,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			client := serveUnix(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				assertRequest(t, r, tc.method, tc.path, tc.body)
				w.WriteHeader(http.StatusNoContent)
			}))
			if err := tc.call(client, t.Context()); err != nil {
				t.Fatal(err)
			}
		})
	}
}

func TestConfigureVsock(t *testing.T) {
	client := serveUnix(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		assertRequest(t, r, http.MethodPut, "/vsock", `{"guest_cid":3,"uds_path":"/vs.sock"}`)
		w.WriteHeader(http.StatusNoContent)
	}))
	if err := client.ConfigureVsock(t.Context(), VsockConfig{GuestCID: 3, UDSPath: "/vs.sock"}); err != nil {
		t.Fatal(err)
	}
	if err := client.ConfigureVsock(t.Context(), VsockConfig{GuestCID: 2, UDSPath: "/vs.sock"}); !errors.Is(err, ErrInvalidValue) {
		t.Fatalf("reserved CID: %v", err)
	}
}

func assertRequest(t *testing.T, r *http.Request, method, path, body string) {
	t.Helper()
	data, err := io.ReadAll(r.Body)
	if err != nil {
		t.Errorf("read request: %v", err)
		return
	}

	type request struct {
		Method      string
		Path        string
		Accept      string
		ContentType string
		Body        string
	}
	contentType := ""
	if body != "" {
		contentType = "application/json"
	}
	want := request{
		Method:      method,
		Path:        path,
		Accept:      "application/json",
		ContentType: contentType,
		Body:        body,
	}
	got := request{
		Method:      r.Method,
		Path:        r.URL.RequestURI(),
		Accept:      r.Header.Get("Accept"),
		ContentType: r.Header.Get("Content-Type"),
		Body:        string(data),
	}
	if diff := cmp.Diff(want, got); diff != "" {
		t.Errorf("request (-want +got):\n%s", diff)
	}
}

func TestHTTPErrorPreservesFault(t *testing.T) {
	client := serveUnix(t, http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		writeResponse(t, w, http.StatusBadRequest, `{"fault_message":"machine configuration is invalid"}`)
	}))

	var apiErr *HTTPError
	err := client.ConfigureMachine(t.Context(), MachineConfig{})
	if !errors.As(err, &apiErr) {
		t.Fatalf("expected HTTPError, got %v", err)
	}
	want := HTTPError{
		Operation:    "configure machine",
		StatusCode:   http.StatusBadRequest,
		FaultMessage: "machine configuration is invalid",
	}
	if diff := cmp.Diff(want, *apiErr); diff != "" {
		t.Errorf("HTTP fault (-want +got):\n%s", diff)
	}
}

func TestRejectsUnexpectedSuccessStatus(t *testing.T) {
	client := serveUnix(t, http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusOK)
	}))
	err := client.StartInstance(t.Context())
	var apiErr *HTTPError
	if !errors.Is(err, ErrInvalidResponse) || !errors.As(err, &apiErr) || apiErr.StatusCode != http.StatusOK {
		t.Fatalf("expected contract violation with HTTP 200, got %v", err)
	}
}

func TestVersionResponseValidation(t *testing.T) {
	tests := []struct {
		name string
		body string
	}{
		{name: "malformed", body: `{"firecracker_version":`},
		{name: "trailing data", body: `{"firecracker_version":"1.17.0"} {}`},
		{name: "missing", body: `{}`},
		{name: "null", body: `{"firecracker_version":null}`},
		{name: "wrong type", body: `{"firecracker_version":1}`},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			client := serveUnix(t, http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				writeResponse(t, w, http.StatusOK, tc.body)
			}))
			if _, err := client.GetVersion(t.Context()); !errors.Is(err, ErrInvalidResponse) {
				t.Fatalf("expected invalid response, got %v", err)
			}
		})
	}
}

func TestInvalidHTTPFaultPreservesStatusAndCause(t *testing.T) {
	client := serveUnix(t, http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		writeResponse(t, w, http.StatusBadRequest, `{"fault_message":`)
	}))
	err := client.StartInstance(t.Context())
	var apiErr *HTTPError
	var syntaxErr *json.SyntaxError
	if !errors.As(err, &apiErr) || apiErr.StatusCode != http.StatusBadRequest || !errors.As(err, &syntaxErr) {
		t.Fatalf("expected HTTP 400 and JSON syntax error, got %v", err)
	}
}

func TestOversizedResponse(t *testing.T) {
	for _, status := range []int{http.StatusOK, http.StatusBadRequest} {
		t.Run(http.StatusText(status), func(t *testing.T) {
			client := serveUnix(t, http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				writeResponse(t, w, status, strings.Repeat(" ", maxResponseBytes+1))
			}))
			_, err := client.GetVersion(t.Context())
			if !errors.Is(err, ErrResponseTooLarge) {
				t.Fatalf("expected oversized response, got %v", err)
			}
			if status == http.StatusBadRequest {
				var apiErr *HTTPError
				if !errors.As(err, &apiErr) || apiErr.StatusCode != status {
					t.Fatalf("expected HTTP 400 alongside size error, got %v", err)
				}
			}
		})
	}
}

func TestRejectsUnsafeDriveIDsBeforeDial(t *testing.T) {
	client := newTestClient(t, socketPath(t))
	for _, id := range []string{"", ".", "..", "a/../b", "a%2fb", "a?b", "a#b", "a\\b", "a b", "á"} {
		if err := client.ConfigureDrive(t.Context(), Drive{ID: id}); !errors.Is(err, ErrInvalidDriveID) {
			t.Errorf("drive ID %q: expected invalid ID, got %v", id, err)
		}
	}
}

// Named string types admit arbitrary values, so the client validates enum
// fields against the Swagger sets before dialing. The socket below does not
// exist: a validation error proves the dial never happened, and a dial error
// on valid values proves validation let them through.
func TestRejectsInvalidEnumValuesBeforeDial(t *testing.T) {
	client := newTestClient(t, socketPath(t))
	bogusTemplate := CPUTemplate("bogus")
	bogusHugePages := HugePages("bogus")
	bogusCache := CacheType("bogus")
	bogusEngine := IOEngine("bogus")
	tests := []struct {
		name string
		call func() error
	}{
		{"cpu_template", func() error {
			return client.ConfigureMachine(t.Context(), MachineConfig{CPUTemplate: &bogusTemplate})
		}},
		{"huge_pages", func() error {
			return client.ConfigureMachine(t.Context(), MachineConfig{HugePages: &bogusHugePages})
		}},
		{"cache_type", func() error {
			return client.ConfigureDrive(t.Context(), Drive{ID: "data", CacheType: &bogusCache})
		}},
		{"io_engine", func() error {
			return client.ConfigureDrive(t.Context(), Drive{ID: "data", IOEngine: &bogusEngine})
		}},
	}
	for _, tc := range tests {
		if err := tc.call(); !errors.Is(err, ErrInvalidValue) {
			t.Errorf("%s: expected invalid value, got %v", tc.name, err)
		}
	}

	validTemplate := CPUTemplateC3
	if err := client.ConfigureMachine(t.Context(), MachineConfig{CPUTemplate: &validTemplate}); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("valid cpu_template: expected dial error after validation, got %v", err)
	}
}

func writeResponse(t *testing.T, w http.ResponseWriter, status int, body string) {
	t.Helper()
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	if _, err := io.WriteString(w, body); err != nil {
		t.Errorf("write fixture response: %v", err)
	}
}

func TestConfigureNetwork(t *testing.T) {
	client := serveUnix(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		assertRequest(t, r, http.MethodPut, "/network-interfaces/eth0",
			`{"iface_id":"eth0","host_dev_name":"jj-tap","guest_mac":"02:4a:55:00:00:02"}`)
		w.WriteHeader(http.StatusNoContent)
	}))
	good := NetworkInterface{ID: "eth0", HostDev: "jj-tap", GuestMAC: "02:4a:55:00:00:02"}
	if err := client.ConfigureNetwork(t.Context(), good); err != nil {
		t.Fatal(err)
	}
	for _, bad := range []NetworkInterface{
		{
			ID:       "eth/0",
			HostDev:  good.HostDev,
			GuestMAC: good.GuestMAC,
		},
		{
			ID:       good.ID,
			HostDev:  strings.Repeat("x", 16),
			GuestMAC: good.GuestMAC,
		},
		{
			ID:       good.ID,
			HostDev:  good.HostDev,
			GuestMAC: "ff:ff:ff:ff:ff:ff",
		},
	} {
		if err := client.ConfigureNetwork(t.Context(), bad); !errors.Is(err, ErrInvalidValue) {
			t.Errorf("invalid network config %+v: %v", bad, err)
		}
	}
}
