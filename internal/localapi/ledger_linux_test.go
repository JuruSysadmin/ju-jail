package localapi

import (
	"errors"
	"net/http"
	"testing"
	"time"
)

func testLaunch() launchSpec {
	return launchSpec{TemplateID: "base", TTL: 15, VCPUs: 1, MemoryMiB: 256}
}

func TestCreationLedgerSurvivesRestart(t *testing.T) {
	dir := t.TempDir()
	first, err := openLedger(dir)
	if err != nil {
		t.Fatal(err)
	}
	missing := func(string) (session, bool) { return nil, false }
	launch := testLaunch()
	launch.recoveryCgroup = "/sys/fs/cgroup/ju-jail.service"
	hash, entry, create, err := first.begin("principal-a", "confirmed", launch, missing, nil)
	if err != nil || !create {
		t.Fatalf("first reservation: %v", err)
	}
	if _, _, create, err := first.begin("principal-a", "confirmed", testLaunch(), missing, nil); create || !errors.Is(err, errPending) {
		t.Fatalf("concurrent replay: %v", err)
	}
	entry.Status, entry.Expires = http.StatusCreated, time.Now().UTC().Add(15*time.Second)
	if err := first.finish(hash, entry); err != nil {
		t.Fatal(err)
	}
	launch.networked = true
	if _, _, create, err := first.begin("principal-a", "uncertain", launch, missing, nil); err != nil || !create {
		t.Fatalf("pending reservation: %v", err)
	}
	if err := first.close(); err != nil {
		t.Fatal(err)
	}
	checkLedgerReplay(t, dir, entry)
}

func TestCreationLedgerSeparatesPrincipals(t *testing.T) {
	dir := t.TempDir()
	records, err := openLedger(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		if err := records.close(); err != nil {
			t.Error(err)
		}
	}()
	missing := func(string) (session, bool) { return nil, false }
	_, first, create, err := records.begin("principal-a", "same-key", testLaunch(), missing, nil)
	if err != nil || !create {
		t.Fatalf("first principal reservation: create=%v err=%v", create, err)
	}
	_, second, create, err := records.begin("principal-b", "same-key", testLaunch(), missing, nil)
	if err != nil || !create {
		t.Fatalf("second principal reservation: create=%v err=%v", create, err)
	}
	if first.ID == second.ID || first.Owner != "principal-a" || second.Owner != "principal-b" {
		t.Fatalf("principal reservations were not isolated: first=%+v second=%+v", first, second)
	}
	if _, _, create, err := records.begin("principal-a", "same-key", testLaunch(), missing, nil); create || !errors.Is(err, errPending) {
		t.Fatalf("first principal replay: create=%v err=%v", create, err)
	}
}

func checkLedgerReplay(t *testing.T, dir string, want creation) {
	t.Helper()
	recovered, err := openLedger(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		if err := recovered.close(); err != nil {
			t.Error(err)
		}
	}()
	missing := func(string) (session, bool) { return nil, false }
	if _, got, create, err := recovered.begin("principal-a", "confirmed", testLaunch(), missing, nil); create || err != nil || got != want {
		t.Fatalf("replayed result: %+v, %v", got, err)
	}
	if _, got, create, err := recovered.begin("principal-a", "uncertain", testLaunch(), missing, nil); create ||
		!errors.Is(err, errUncertain) || got.NetworkRecoveryCgroup != want.RecoveryCgroup || got.RecoveryCgroup != "" {
		t.Fatalf("uncertain network record: %+v, %v", got, err)
	}
}
