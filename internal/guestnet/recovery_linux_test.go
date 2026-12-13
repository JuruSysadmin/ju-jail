package guestnet

import (
	"encoding/json"
	"net/netip"
	"os"
	"strings"
	"testing"
)

func TestNetworkRecoveryRecord(t *testing.T) {
	root := openRecoveryTestWorkspace(t)
	if err := root.WriteFile(recoveryFile+".tmp", []byte("partial"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := Recover(t.Context(), root); err != nil {
		t.Fatalf("ignored temporary record: %v", err)
	}
	if err := root.Remove(recoveryFile + ".tmp"); err != nil {
		t.Fatal(err)
	}
	token := strings.Repeat("a", 26)
	block := netip.MustParsePrefix("10.21.0.0/29")
	if err := saveRecovery(root, token, block); err != nil {
		t.Fatal(err)
	}
	scope, err := currentHostScope()
	if err != nil {
		t.Fatal(err)
	}
	if record, err := readRecovery(root); err != nil || record != (recoveryRecord{Host: scope, Token: token, Block: block}) {
		t.Fatalf("reopened network recovery record: %+v, %v", record, err)
	}
	if err := root.WriteFile(recoveryFile, []byte("partial"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := Recover(t.Context(), root); err == nil {
		t.Fatal("accepted an invalid final record")
	}
}

func TestNetworkRecoveryChecksHostScope(t *testing.T) {
	root := openRecoveryTestWorkspace(t)
	scope, err := currentHostScope()
	if err != nil {
		t.Fatal(err)
	}
	record := recoveryRecord{Host: scope, Token: strings.Repeat("a", 26), Block: netip.MustParsePrefix("10.21.0.0/29")}
	record.Host.Namespace = "net:[0]"
	writeRecoveryTestRecord(t, root, record)
	if err := Recover(t.Context(), root); err == nil {
		t.Fatal("accepted a different host network namespace")
	}
	record.Host.Boot = "00000000-0000-0000-0000-000000000000"
	writeRecoveryTestRecord(t, root, record)
	if err := Recover(t.Context(), root); err != nil {
		t.Fatalf("expected old boot state to be ignored: %v", err)
	}
}

func openRecoveryTestWorkspace(t *testing.T) *os.Root {
	t.Helper()
	root, err := os.OpenRoot(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := root.Close(); err != nil {
			t.Error(err)
		}
	})
	return root
}

func writeRecoveryTestRecord(t *testing.T, root *os.Root, record recoveryRecord) {
	t.Helper()
	data, err := json.Marshal(record)
	if err != nil {
		t.Fatal(err)
	}
	if err := root.WriteFile(recoveryFile, data, 0o600); err != nil {
		t.Fatal(err)
	}
}
