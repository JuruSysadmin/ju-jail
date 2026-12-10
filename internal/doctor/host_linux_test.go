package doctor

import (
	"debug/elf"
	"encoding/binary"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/google/go-cmp/cmp"
	"golang.org/x/sys/unix"
)

func TestFirecrackerCompatibility(t *testing.T) {
	const success = "ELF sem PT_INTERP"
	for _, tc := range []struct {
		name string
		data []byte
		want string
	}{
		{"ausente", nil, "executável firecracker não encontrado"},
		{"inválido", []byte("not ELF"), "não foi possível ler o executável ELF"},
		{"arquitetura incompatível", executableELF(elf.EM_AARCH64, uint32(elf.PT_LOAD)), "arquitetura ELF incompatível"},
		{"dinâmico", executableELF(elf.EM_X86_64, uint32(elf.PT_INTERP)), "ELF com interpretador dinâmico (PT_INTERP)"},
		{"sem interpretador", executableELF(elf.EM_X86_64, uint32(elf.PT_LOAD)), success},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			t.Setenv("PATH", dir)
			if tc.data != nil {
				if err := os.WriteFile(filepath.Join(dir, "firecracker"), tc.data, 0o700); err != nil { // #nosec G306 -- executable fixture in a private test directory.
					t.Fatal(err)
				}
			}
			r := checkFirecracker("amd64")
			detail := r.detail
			if r.err != nil {
				detail = r.err.Error()
			}
			if (r.err == nil) != (tc.want == success) || !strings.Contains(detail, tc.want) {
				t.Fatalf("resultado = %q, erro = %v; esperava %q", detail, r.err, tc.want)
			}
		})
	}
}

// Minimal ELF64 header and program header for the structural probe.
func executableELF(machine elf.Machine, program uint32) []byte {
	const headerSize, programSize = 64, 56
	var b [headerSize + programSize]byte
	copy(b[:], "\x7fELF\x02\x01\x01")
	binary.LittleEndian.PutUint16(b[16:], uint16(elf.ET_DYN))
	binary.LittleEndian.PutUint16(b[18:], uint16(machine))
	binary.LittleEndian.PutUint32(b[20:], uint32(elf.EV_CURRENT))
	binary.LittleEndian.PutUint64(b[32:], headerSize)
	binary.LittleEndian.PutUint16(b[52:], headerSize)
	binary.LittleEndian.PutUint16(b[54:], programSize)
	binary.LittleEndian.PutUint16(b[56:], 1)
	binary.LittleEndian.PutUint32(b[64:], program)
	binary.LittleEndian.PutUint32(b[68:], uint32(elf.PF_R|elf.PF_X))
	return b[:]
}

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
