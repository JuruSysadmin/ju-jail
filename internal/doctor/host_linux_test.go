package doctor

import (
	"errors"
	"os"
	"path/filepath"
	"testing"

	"github.com/google/go-cmp/cmp"
	"golang.org/x/sys/unix"
)

func TestCheckKVMPropagatesOpenError(t *testing.T) {
	result := checkKVM(filepath.Join(t.TempDir(), "missing"))
	if !errors.Is(result.err, os.ErrNotExist) {
		t.Fatalf("esperava erro de abertura, obtive %v", result.err)
	}
}

func TestCheckKVMRejectsFileWithoutKVMAPI(t *testing.T) {
	path := filepath.Join(t.TempDir(), "not-kvm")
	if err := os.WriteFile(path, nil, 0o600); err != nil {
		t.Fatal(err)
	}

	result := checkKVM(path)
	if !errors.Is(result.err, unix.ENOTTY) {
		t.Fatalf("esperava ENOTTY do ioctl, obtive %v", result.err)
	}
}

func TestCheckTUNPropagatesOpenError(t *testing.T) {
	result := checkTUN(filepath.Join(t.TempDir(), "missing"))
	if !errors.Is(result.err, os.ErrNotExist) {
		t.Fatalf("esperava erro de abertura, obtive %v", result.err)
	}
}

func TestCheckExecutableUsesPath(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("PATH", dir)
	path := filepath.Join(dir, "firecracker")
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(exe, path); err != nil {
		t.Fatal(err)
	}

	want := result{
		name:   "firecracker",
		detail: path,
		err:    nil,
	}
	got := checkExecutable("firecracker")
	if diff := cmp.Diff(want, got, cmp.AllowUnexported(result{})); diff != "" {
		t.Errorf("resultado inesperado para firecracker (-want +got):\n%s", diff)
	}
	if missing := checkExecutable("jailer"); missing.err == nil {
		t.Error("esperava erro para jailer ausente")
	}
}
