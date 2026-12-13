//go:build first_boot_integration

package localapi

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"
)

func runAPILoadSmoke(t *testing.T, ctx context.Context, host string, cfg SupervisorConfig) {
	t.Helper()
	client := &http.Client{Timeout: 120 * time.Second}
	for round := range 3 {
		t.Run(fmt.Sprintf("round-%d", round+1), func(t *testing.T) {
			runAPILoadRound(t, ctx, client, host, cfg, round)
		})
	}
}

func runAPILoadRound(t *testing.T, ctx context.Context, client *http.Client, host string, cfg SupervisorConfig, round int) {
	t.Helper()
	const callers = 8
	created := make([]string, callers)
	t.Run("create", func(t *testing.T) {
		for i := range created {
			t.Run(strconv.Itoa(i), func(t *testing.T) {
				t.Parallel()
				key := fmt.Sprintf("load-%d-%d", round, i)
				created[i] = createUnderLoad(t, ctx, client, host, key, cfg.MaxTTL)
			})
		}
	})
	created = slices.DeleteFunc(created, func(address string) bool { return address == "" })
	if len(created) != cfg.MaxSandboxes {
		t.Errorf("admitted %d of %d requests, expected %d", len(created), callers, cfg.MaxSandboxes)
	}
	t.Run("stop", func(t *testing.T) {
		for i, address := range created {
			t.Run(strconv.Itoa(i), func(t *testing.T) {
				t.Parallel()
				stopRealSandbox(t, ctx, client, address, cfg)
			})
		}
	})
}

func createUnderLoad(t *testing.T, ctx context.Context, client *http.Client, host, key string, ttl int) string {
	t.Helper()
	body := fmt.Sprintf(`{"template_id":"base","ttl_seconds":%d}`, ttl)
	response := request(t, ctx, client, http.MethodPost, host+"/v1/sandboxes", "application/json", key, strings.NewReader(body))
	defer closeSmokeResponse(t, response)
	if response.StatusCode == http.StatusServiceUnavailable {
		var fault problem
		if err := json.NewDecoder(response.Body).Decode(&fault); err != nil || fault.Code != "capacity" {
			t.Fatalf("expected capacity rejection, got %+v: %v", fault, err)
		}
		return ""
	}
	location := response.Header.Get("Location")
	if response.StatusCode != http.StatusCreated || sandboxIDFromPath(location) == "" {
		t.Fatalf("create status=%d location=%q", response.StatusCode, location)
	}
	return host + location
}
