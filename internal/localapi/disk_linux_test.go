package localapi

import (
	"bytes"
	"errors"
	"log/slog"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"testing"

	"golang.org/x/sys/unix"

	"runner/internal/sandbox"
)

func TestDiskAdmissionReservesSpaceAcrossConcurrentStarts(t *testing.T) {
	guard := newDiskGuard(SupervisorConfig{Workspace: "/workspace", MinFreeDiskMiB: 1})
	const requestBytes = 1 << 20
	guard.probe = func(string) (diskSample, error) {
		return diskSample{available: guard.floor + 2*requestBytes}, nil
	}
	var wg sync.WaitGroup
	accepted := make(chan string, 12)
	for i := range cap(accepted) {
		wg.Go(func() {
			id := strconv.Itoa(i)
			if err := guard.reserve(id, requestBytes); err == nil {
				accepted <- id
			} else {
				var denial *sandbox.CapacityError
				if !errors.As(err, &denial) || denial.Resource != "workspace disk" {
					t.Errorf("unexpected disk admission error: %v", err)
				}
			}
		})
	}
	wg.Wait()
	close(accepted)
	if len(accepted) != 2 {
		t.Fatalf("admitted %d copies, expected 2", len(accepted))
	}
	for id := range accepted {
		guard.release(id)
	}
	if err := guard.reserve("next", 2*requestBytes); err != nil {
		t.Fatal(err)
	}
	guard.release("next")
}

func TestDiskAdmissionPreservesIdempotencyOnDenial(t *testing.T) {
	s, _ := newTestSupervisor(t)
	s.disk = newDiskGuard(SupervisorConfig{Workspace: "/workspace"})
	sample := diskSample{available: s.disk.floor}
	s.disk.probe = func(string) (diskSample, error) { return sample, nil }
	handler := s.handler()
	create := func(key string) int {
		return loadRequest(t.Context(), handler, http.MethodPost, "/v1/sandboxes", key, `{"template_id":"base","ttl_seconds":15}`).Code
	}
	if status := create("before-cleanup"); status != http.StatusServiceUnavailable || len(s.records.entries) != 0 {
		t.Fatalf("low disk: status=%d ledger entries=%d", status, len(s.records.entries))
	}
	sample.available += provisionDiskOverhead
	sample.totalInodes, sample.freeInodes = 1000, 191
	if status := create("before-cleanup"); status != http.StatusServiceUnavailable {
		t.Fatalf("low inodes: status=%d", status)
	}
	sample.freeInodes = 192
	if status := create("before-cleanup"); status != http.StatusCreated {
		t.Fatalf("request denied after space was freed: %d", status)
	}
	sample.available = 0
	if status := create("before-cleanup"); status != http.StatusCreated || s.disk.reserved != 0 {
		t.Fatalf("existing key was blocked or left a reservation: status=%d reserved=%d", status, s.disk.reserved)
	}
}

func TestDiskMonitorReportsPressureAndRecovery(t *testing.T) {
	guard := newDiskGuard(SupervisorConfig{
		Workspace: "/work", Templates: []TemplateConfig{{RootFS: "/images/guest.ext4", Kernel: "/images/kernel", Manifest: "/images/manifest"}},
	})
	var output bytes.Buffer
	logger := slog.New(slog.NewTextHandler(&output, nil))
	previous := make(map[string]string)
	sample := diskSample{filesystem: unix.Fsid{Val: [2]int32{1, 2}}, total: 100 << 30, available: 9 << 30}
	guard.probe = func(string) (diskSample, error) { return sample, nil }
	guard.reportDisk(t.Context(), logger, previous)
	guard.reportDisk(t.Context(), logger, previous)
	sample.available = 1 << 30
	guard.reportDisk(t.Context(), logger, previous)
	sample.available = 20 << 30
	guard.reportDisk(t.Context(), logger, previous)
	for _, status := range []string{"low", "critical", "ok"} {
		if got := strings.Count(output.String(), "status="+status); got != 1 {
			t.Errorf("reported status %q %d times: %s", status, got, output.String())
		}
	}
}
