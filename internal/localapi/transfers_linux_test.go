package localapi

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/url"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"runner/internal/access"
	"runner/internal/sandbox"
)

type testObjects struct {
	data  map[string][]byte
	fault error
}

func (o *testObjects) signPut(context.Context, string, int64, time.Duration) (string, error) {
	return "https://objects.example/put", o.fault
}

func (o *testObjects) signGet(context.Context, string, time.Duration) (string, error) {
	return "https://objects.example/get", o.fault
}

func (o *testObjects) get(_ context.Context, id string, size int64, to io.WriterAt) error {
	if o.fault != nil {
		return o.fault
	}
	object, ok := o.data[id]
	if !ok {
		return errObjectMissing
	}
	if int64(len(object)) != size {
		return errObjectSize
	}
	_, err := to.WriteAt(object, 0)
	return err
}

func (o *testObjects) put(_ context.Context, id string, _ int64, body io.ReadSeeker) error {
	contents, err := io.ReadAll(body)
	if err != nil {
		return err
	}
	if _, exists := o.data[id]; exists {
		return errConflict
	}
	o.data[id] = contents
	return nil
}

func (o *testObjects) remove(_ context.Context, id string) error {
	if o.fault != nil {
		return o.fault
	}
	delete(o.data, id)
	return nil
}

func transferTestState(t *testing.T) (*transfers, *testObjects, *testGuest) {
	t.Helper()
	objects := &testObjects{data: make(map[string][]byte)}
	state, err := openTransfers(filepath.Join(t.TempDir(), "r2"), objects, slog.New(slog.DiscardHandler))
	if err != nil {
		t.Fatal(err)
	}
	return state, objects, &testGuest{files: make(map[string][]byte)}
}

func uploadRequest(payload []byte) transferRequest {
	sum := sha256.Sum256(payload)
	return transferRequest{Direction: "upload", Path: "artifacts.bin", Size: int64(len(payload)), Digest: hex.EncodeToString(sum[:])}
}

func reserveTest(t *testing.T, leases *transfers, instance session, key string, input transferRequest) transferReply {
	t.Helper()
	lease, err := leases.reserve(t.Context(), "alice", "sandbox-a", key, instance, input)
	if err != nil {
		t.Fatal(err)
	}
	return lease
}

func importTest(t *testing.T, leases *transfers, id string) error {
	t.Helper()
	run, item, reply, err := leases.claim(t.Context(), "sandbox-a", "alice", id, "upload")
	if item == nil {
		return err
	}
	return leases.finish(item, reply, leases.importFile(run, item), false)
}

func TestTransferRoundTripAndCleanup(t *testing.T) {
	leases, storage, guest := transferTestState(t)
	payload := bytes.Repeat([]byte{0x01, 0xef, 0x00}, (30<<20)/3)
	input := uploadRequest(payload)
	upload := reserveTest(t, leases, guest, "upload", input)
	duplicate := reserveTest(t, leases, guest, "upload", input)
	if duplicate != upload {
		t.Fatal("idempotent upload did not return same reservation")
	}
	if err := storage.put(t.Context(), upload.ID, input.Size, bytes.NewReader(payload)); err != nil {
		t.Fatal(err)
	}
	if err := storage.put(t.Context(), upload.ID, input.Size, bytes.NewReader([]byte("replacement"))); !errors.Is(err, errConflict) {
		t.Fatalf("PUT replay: %v", err)
	}
	if err := importTest(t, leases, upload.ID); err != nil {
		t.Fatal(err)
	}
	if err := importTest(t, leases, upload.ID); err != nil {
		t.Fatal(err)
	}
	download := reserveTest(t, leases, guest, "download", transferRequest{Direction: "download", Path: input.Path})
	run, item, _, err := leases.claim(t.Context(), "sandbox-a", "alice", download.ID, "download")
	if err != nil || item == nil {
		t.Fatalf("claim: %v", err)
	}
	reply, err := leases.exportFile(run, item)
	if err := leases.finish(item, reply, err, true); err != nil {
		t.Fatal(err)
	}
	if reply.Digest != input.Digest || reply.Size != input.Size || !bytes.Equal(storage.data[reply.ID], payload) {
		t.Fatal("download did not equal upload")
	}
	checkTransferCleanup(t, leases, storage, upload.ID, download.ID)
}

func checkTransferCleanup(t *testing.T, leases *transfers, storage *testObjects, uploadID, downloadID string) {
	t.Helper()
	if _, _, _, err := leases.claim(t.Context(), "sandbox-a", "bob", downloadID, "download"); !errors.Is(err, errMissing) {
		t.Fatalf("cross-principal download: %v", err)
	}
	if leases.cancel("sandbox-a", "alice", downloadID, func(access.Scope) bool { return false }) {
		t.Fatal("cancellation accepted without file scope")
	}
	if !leases.cancel("sandbox-a", "alice", downloadID, func(scope access.Scope) bool { return scope == access.ScopeSandboxFilesRead }) {
		t.Fatal("download release rejected")
	}
	leases.sweep(t.Context(), false)
	if len(storage.data) != 0 || len(leases.items) != 2 {
		t.Fatal("objects must be removed while reservations remain for signed URL expiry")
	}
	// Model a late client replay after deletion. The expiry sweep must remove it.
	storage.data[uploadID] = []byte("late replay")
	for _, item := range leases.items {
		item.holdUntil = time.Now().Add(-time.Second)
	}
	leases.sweep(t.Context(), false)
	if len(storage.data) != 0 || len(leases.items) != 0 {
		t.Fatal("late replay leaked storage or reservation")
	}
}

func TestTransferRejectsLengthAndDigestBeforeGuestWrite(t *testing.T) {
	for _, replacement := range []string{"", "broken", "too long!"} {
		t.Run(replacement, func(t *testing.T) {
			leases, storage, guest := transferTestState(t)
			request := uploadRequest([]byte("upload"))
			guest.files[request.Path] = []byte("prior")
			lease := reserveTest(t, leases, guest, "upload", request)
			storage.data[lease.ID] = []byte(replacement)
			if err := importTest(t, leases, lease.ID); !errors.Is(err, sandbox.ErrFileIntegrity) {
				t.Fatalf("import: %v", err)
			}
			if string(guest.files[request.Path]) != "prior" {
				t.Fatal("invalid upload modified the destination")
			}
		})
	}
}

func TestTransferExpirationAndRecovery(t *testing.T) {
	leases, storage, guest := transferTestState(t)
	lease := reserveTest(t, leases, guest, "upload", uploadRequest([]byte("payload")))
	run, item, _, err := leases.claim(t.Context(), "sandbox-a", "alice", lease.ID, "upload")
	if err != nil || item == nil {
		t.Fatalf("claim: %v", err)
	}
	leases.invalidateSandbox("sandbox-a")
	if !errors.Is(run.Err(), context.Canceled) {
		t.Fatal("stop did not cancel working lease")
	}
	if err := leases.finish(item, transferReply{}, run.Err(), false); !errors.Is(err, context.Canceled) {
		t.Fatalf("finish: %v", err)
	}
	storage.data[lease.ID] = []byte("abandoned")
	recovered, err := openTransfers(leases.dir, storage, slog.New(slog.DiscardHandler))
	if err != nil {
		t.Fatal(err)
	}
	if _, _, _, err := recovered.claim(t.Context(), "sandbox-successor", "alice", lease.ID, "upload"); !errors.Is(err, errMissing) {
		t.Fatalf("old lease accepted: %v", err)
	}
	recovered.sweep(t.Context(), false)
	if len(storage.data) != 0 || len(recovered.items) != 1 {
		t.Fatal("recovery must delete objects and retain the replay window")
	}
}

func TestR2PresignBindsLengthAndCreateOnly(t *testing.T) {
	account := strings.Repeat("a", 32)
	store, err := (r2Config{Account: account, Bucket: "private-test"}).client("synthetic-access", "synthetic-secret")
	if err != nil {
		t.Fatal(err)
	}
	signed, err := store.signPut(t.Context(), "example-id", 30<<20, 40*time.Second)
	if err != nil {
		t.Fatal(err)
	}
	location, err := url.Parse(signed)
	if err != nil {
		t.Fatal(err)
	}
	query := location.Query()
	if location.Host != account+".r2.cloudflarestorage.com" || location.Path != "/private-test/transfers/example-id" ||
		query.Get("X-Amz-SignedHeaders") != "content-length;host;if-none-match" || query.Get("X-Amz-Expires") != "40" {
		t.Fatal("wrong signing destination, policy or lease TTL")
	}
}

func TestTransferQuotaTimeoutAndStorageFailure(t *testing.T) {
	leases, storage, guest := transferTestState(t)
	input := uploadRequest([]byte("payload"))
	var first transferReply
	for index := range transferSlots {
		reply := reserveTest(t, leases, guest, string(rune('a'+index)), input)
		if index == 0 {
			first = reply
		}
	}
	if _, err := leases.reserve(t.Context(), "bob", "sandbox-b", "over", guest, input); !errors.Is(err, errTransferCapacity) {
		t.Fatalf("quota: %v", err)
	}
	storage.fault = errObjectStore
	if err := importTest(t, leases, first.ID); !errors.Is(err, errObjectStore) {
		t.Fatalf("storage error: %v", err)
	}
	leases.items[first.ID].reply.Expires = time.Now().Add(-time.Second)
	if err := importTest(t, leases, first.ID); !errors.Is(err, errTransferExpired) {
		t.Fatalf("expiry: %v", err)
	}
	leases.sweep(t.Context(), false)
	if len(leases.items) != transferSlots || leases.items[first.ID].cleaned {
		t.Fatal("cleanup failure must preserve charged storage")
	}
}

func TestTransferHTTPAuthorizationAndCommit(t *testing.T) {
	s, guest := newTestSupervisor(t)
	leases, objects, _ := transferTestState(t)
	s.transfers, s.authMode = leases, access.ModeCloudflare
	s.principals = map[string]access.Principal{
		"alice": {ID: "alice", Scopes: []access.Scope{access.ScopeSandboxCreate, access.ScopeSandboxFilesWrite}},
		"bob":   {ID: "bob", Scopes: []access.Scope{access.ScopeSandboxFilesWrite}},
	}
	post := func(method, path, identity, key string, body []byte, status int) []byte {
		t.Helper()
		req := httptest.NewRequestWithContext(t.Context(), method, path, bytes.NewReader(body))
		req.Header.Set("X-Ju-Jail-Auth-Mode", access.ModeCloudflare)
		req.Header.Set("X-Ju-Jail-Service-Identity", identity)
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Idempotency-Key", key)
		res := httptest.NewRecorder()
		s.handler().ServeHTTP(res, req)
		if res.Code != status {
			t.Fatalf("%s status = %d, want %d", method, res.Code, status)
		}
		return res.Body.Bytes()
	}
	var created sandboxReply
	encoded := post(http.MethodPost, "/v1/sandboxes", "alice", "create", []byte(`{"template_id":"base"}`), http.StatusCreated)
	if err := json.Unmarshal(encoded, &created); err != nil {
		t.Fatal(err)
	}
	path := "/v1/sandboxes/" + created.ID + "/files/transfers"
	payload := []byte("verified")
	data, err := json.Marshal(uploadRequest(payload))
	if err != nil {
		t.Fatal(err)
	}
	post(http.MethodPost, path, "bob", "upload", data, http.StatusNotFound)
	post(http.MethodPost, path, "", "upload", data, http.StatusUnauthorized)
	var lease transferReply
	if err := json.Unmarshal(post(http.MethodPost, path, "alice", "upload", data, http.StatusCreated), &lease); err != nil {
		t.Fatal(err)
	}
	objects.data[lease.ID] = payload
	post(http.MethodPut, path+"/"+lease.ID, "bob", "", nil, http.StatusNotFound)
	post(http.MethodPut, path+"/"+lease.ID, "alice", "", nil, http.StatusNoContent)
	if actual := guest.files["artifacts.bin"]; !bytes.Equal(actual, payload) {
		t.Fatal("commit did not publish the validated upload")
	}
}
