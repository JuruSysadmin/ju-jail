package doctor

import (
	"debug/elf"
	"errors"
	"fmt"
	"os/exec"
)

func checkFirecracker(goarch string) result {
	r := checkExecutable("firecracker")
	if errors.Is(r.err, exec.ErrNotFound) {
		r.err = fmt.Errorf("executável firecracker não encontrado: %w", r.err)
	}
	if r.err != nil {
		return r
	}
	path := r.detail
	f, err := elf.Open(path)
	if err != nil {
		r.err = fmt.Errorf("%s: não foi possível ler o executável ELF: %w", path, err)
		return r
	}
	r.err = errors.Join(checkFirecrackerELF(f, goarch), f.Close())
	if r.err != nil {
		r.err = fmt.Errorf("%s: %w", path, r.err)
		return r
	}
	r.detail = path + ": ELF sem PT_INTERP, pré-requisito do chroot atendido; compatibilidade depende do smoke"
	return r
}

func checkFirecrackerELF(f *elf.File, goarch string) error {
	if f.Type != elf.ET_EXEC && f.Type != elf.ET_DYN {
		return fmt.Errorf("ELF inválido como executável: tipo %s", f.Type)
	}
	if !matchesHost(f, goarch) {
		return fmt.Errorf("arquitetura ELF incompatível: %s/%s/%s para linux/%s", f.Machine, f.Class, f.Data, goarch)
	}
	hasExecutableLoad := false
	for _, prog := range f.Progs {
		if prog.Type == elf.PT_INTERP {
			return errors.New("ELF com interpretador dinâmico (PT_INTERP); o chroot do Ju-Jail requer Firecracker autocontido")
		}
		hasExecutableLoad = hasExecutableLoad || prog.Type == elf.PT_LOAD && prog.Flags&elf.PF_X != 0
	}
	if !hasExecutableLoad {
		return errors.New("ELF inválido como executável: sem segmento PT_LOAD executável")
	}
	return nil
}

func matchesHost(f *elf.File, goarch string) bool {
	if f.Class != elf.ELFCLASS64 || f.Data != elf.ELFDATA2LSB {
		return false
	}
	switch goarch {
	case "amd64":
		return f.Machine == elf.EM_X86_64
	case "arm64":
		return f.Machine == elf.EM_AARCH64
	default:
		return false
	}
}
