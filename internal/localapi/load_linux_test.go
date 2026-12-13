package localapi

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"runner/internal/access"
)

func TestIngressRecoversAfterConcurrentSaturation(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		entered := make(chan struct{}, maxRequests)
		handler := ingress(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Path == "/hold" {
				entered <- struct{}{}
				<-r.Context().Done()
			}
			w.WriteHeader(http.StatusNoContent)
		}))
		release := fillIngress(t, handler, entered)
		defer release()
		excess := make(chan *httptest.ResponseRecorder, 2*maxRequests)
		for range cap(excess) {
			go func() { excess <- loadRequest(t.Context(), handler, http.MethodGet, "/probe", "", "") }()
		}
		for range cap(excess) {
			checkLoadProblem(t, <-excess, http.StatusTooManyRequests, "request_limit")
		}
		release()
		releaseAgain := fillIngress(t, handler, entered)
		releaseAgain()
	})
}

func fillIngress(t *testing.T, handler http.Handler, entered <-chan struct{}) func() {
	t.Helper()
	ctx, cancel := context.WithCancel(t.Context())
	active := make(chan *httptest.ResponseRecorder, maxRequests)
	for range maxRequests {
		go func() { active <- loadRequest(ctx, handler, http.MethodGet, "/hold", "", "") }()
	}
	for range maxRequests {
		<-entered
	}
	return sync.OnceFunc(func() {
		cancel()
		for range maxRequests {
			if rsp := <-active; rsp.Code != http.StatusNoContent {
				t.Errorf("canceled handler returned %d", rsp.Code)
			}
		}
	})
}

func TestConcurrentCreationReplaysOneResult(t *testing.T) {
	s, _ := newTestSupervisor(t)
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	var starts atomic.Int32
	entered, resume := make(chan struct{}, 1), make(chan struct{})
	release := sync.OnceFunc(func() { close(resume) })
	defer release()
	s.start = func(ctx context.Context, _ string, _ launchSpec) (time.Time, error) {
		if starts.Add(1) == 1 {
			entered <- struct{}{}
		}
		select {
		case <-resume:
			return time.Now().Add(time.Minute), nil
		case <-ctx.Done():
			return time.Time{}, ctx.Err()
		}
	}
	handler := s.handler()
	create := func(ttl string) *httptest.ResponseRecorder {
		return loadRequest(ctx, handler, http.MethodPost, "/v1/sandboxes", "same-key", `{"template_id":"base","ttl_seconds":`+ttl+`}`)
	}
	first := make(chan *httptest.ResponseRecorder, 1)
	go func() { first <- create("30") }()
	select {
	case <-entered:
	case response := <-first:
		t.Fatalf("create ended before provisioning: %d %s", response.Code, response.Body.String())
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}
	duplicates := make(chan *httptest.ResponseRecorder, maxRequests-1)
	for range cap(duplicates) {
		go func() { duplicates <- create("30") }()
	}
	for range cap(duplicates) {
		checkLoadProblem(t, awaitLoadResponse(t, ctx, duplicates), http.StatusConflict, "operation_in_progress")
	}
	go func() { duplicates <- create("31") }()
	checkLoadProblem(t, awaitLoadResponse(t, ctx, duplicates), http.StatusConflict, "idempotency_conflict")
	release()
	issued := awaitLoadResponse(t, ctx, first)
	go func() { duplicates <- create("30") }()
	replay := awaitLoadResponse(t, ctx, duplicates)
	if issued.Code != http.StatusCreated || replay.Code != issued.Code || replay.Body.String() != issued.Body.String() || starts.Load() != 1 {
		t.Fatalf("create=%d replay=%d starts=%d", issued.Code, replay.Code, starts.Load())
	}
}

func awaitLoadResponse(t *testing.T, ctx context.Context, results <-chan *httptest.ResponseRecorder) *httptest.ResponseRecorder {
	t.Helper()
	select {
	case response := <-results:
		return response
	case <-ctx.Done():
		t.Fatal(ctx.Err())
		return nil
	}
}

func loadRequest(ctx context.Context, handler http.Handler, method, path, key, body string) *httptest.ResponseRecorder {
	req := httptest.NewRequestWithContext(ctx, method, path, strings.NewReader(body))
	req.Header.Set("X-Ju-Jail-Auth-Mode", access.ModeLocal)
	if key != "" {
		req.Header.Set("Idempotency-Key", key)
		req.Header.Set("Content-Type", "application/json")
	}
	rsp := httptest.NewRecorder()
	handler.ServeHTTP(rsp, req)
	return rsp
}

func checkLoadProblem(t *testing.T, rsp *httptest.ResponseRecorder, status int, code string) {
	t.Helper()
	var problem problem
	if err := json.Unmarshal(rsp.Body.Bytes(), &problem); err != nil || rsp.Code != status || problem.Code != code {
		t.Errorf("expected %d/%s, got %d %s", status, code, rsp.Code, rsp.Body.String())
	}
}
