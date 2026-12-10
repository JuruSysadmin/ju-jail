package jailer

import (
	"math"
	"os"
	"path/filepath"
	"testing"
)

func TestAncestorBudgets(t *testing.T) {
	dir := t.TempDir()
	if err := os.MkdirAll(filepath.Join(dir, "slice", "service"), 0o700); err != nil {
		t.Fatal(err)
	}
	for path, value := range map[string]string{
		"slice/cpu.max": "120001 100000\n", "slice/memory.max": "1073741824\n",
		"slice/service/cpu.max": "max 100000\n", "slice/service/memory.max": "max\n",
	} {
		if err := os.WriteFile(filepath.Join(dir, path), []byte(value), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	root, err := os.OpenRoot(dir)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := root.Close(); err != nil {
			t.Error(err)
		}
	})
	for _, tc := range []struct {
		name        string
		cpu, memory uint64
		ok          bool
	}{
		{"within ancestor", 1200, 1 << 30, true},
		{"over ancestor CPU quota", 1201, 1 << 30, false},
		{"over ancestor memory", 1200, 1<<30 + 1, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			err := checkAncestorBudgets(root, "slice/service", tc.cpu, tc.memory)
			if (err == nil) != tc.ok {
				t.Fatalf("unexpected budget verdict: %v", err)
			}
		})
	}
	if err := root.WriteFile("slice/service/memory.max", []byte("malformed"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := checkAncestorBudgets(root, "slice/service", 1000, 1); err == nil {
		t.Fatal("accepted malformed controller data")
	}
}

func TestCPUCapacityComparisonDoesNotOverflow(t *testing.T) {
	for _, tc := range []struct {
		value string
		want  bool
	}{
		{"18446744073709551615 1000", true},
		{"18446744073709551615 1001", false},
		{"max 1000", true},
	} {
		ok, err := cpuWithinLimit(math.MaxUint64, tc.value)
		if err != nil || ok != tc.want {
			t.Errorf("cpu.max %q: got %v, %v", tc.value, ok, err)
		}
	}
	if _, err := cpuWithinLimit(1000, "max 0"); err == nil {
		t.Fatal("accepted zero CPU period")
	}
}
