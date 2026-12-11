package localapi

import (
	"errors"
	"net/http"
	"testing"
	"time"
)

func TestCreationLedgerSurvivesRestart(t *testing.T) {
	dir := t.TempDir()
	first, err := openLedger(dir)
	if err != nil {
		t.Fatal(err)
	}
	missing := func(string) (session, bool) { return nil, false }
	hash, entry, create, err := first.begin("confirmed", 15, missing)
	if err != nil || !create {
		t.Fatalf("first reservation: %v", err)
	}
	if _, _, create, err := first.begin("confirmed", 15, missing); create || !errors.Is(err, errPending) {
		t.Fatalf("concurrent replay: %v", err)
	}
	entry.Status, entry.Expires = http.StatusCreated, time.Now().UTC().Add(15*time.Second)
	if err := first.finish(hash, entry); err != nil {
		t.Fatal(err)
	}
	if _, _, create, err := first.begin("uncertain", 15, missing); err != nil || !create {
		t.Fatalf("pending reservation: %v", err)
	}
	if err := first.close(); err != nil {
		t.Fatal(err)
	}
	checkLedgerReplay(t, dir, entry)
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
	if _, got, create, err := recovered.begin("confirmed", 15, missing); create || err != nil || got != want {
		t.Fatalf("replayed result: %+v, %v", got, err)
	}
	if _, _, create, err := recovered.begin("uncertain", 15, missing); create || !errors.Is(err, errUncertain) {
		t.Fatalf("uncertain record: %v", err)
	}
}
