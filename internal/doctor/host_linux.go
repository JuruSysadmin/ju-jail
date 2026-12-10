package doctor

import (
	"errors"
	"fmt"
	"os"
	"os/exec"
	"runtime"

	"golang.org/x/sys/unix"
)

// Linux UAPI (include/uapi/linux/kvm.h): _IO(KVMIO, 0x00).
// O código da operação é o mesmo em amd64 e arm64.
const (
	kvmGetAPIVersion = 0xae00
	kvmAPIVersion    = 12
)

func hostChecks() []result {
	return []result{
		memory(),
		checkKVM("/dev/kvm"),
		checkCgroups("/sys/fs/cgroup"),
		checkTUN("/dev/net/tun"),
		checkFirecracker(runtime.GOARCH),
		checkExecutable("jailer"),
	}
}

func memory() result {
	var info unix.Sysinfo_t
	if err := unix.Sysinfo(&info); err != nil {
		return result{name: "Memória", detail: "total indisponível (" + err.Error() + ")"}
	}
	total := float64(info.Totalram) * float64(info.Unit)
	return result{name: "Memória", detail: fmt.Sprintf("%.2f GiB totais", total/(1<<30))}
}

func openDevice(path string) (*os.File, error) {
	return os.OpenFile(path, os.O_RDWR, 0) // #nosec G304 -- production callers supply fixed /dev/kvm and /dev/net/tun paths.
}

func checkKVM(path string) result {
	r := result{name: "KVM"}
	device, err := openDevice(path)
	if err != nil {
		r.err = err
		return r
	}
	// Descritor emprestado ao ioctl enquanto o arquivo permanece aberto.
	version, ioctlErr := unix.IoctlRetInt(int(device.Fd()), kvmGetAPIVersion)
	closeErr := device.Close()
	if ioctlErr != nil {
		r.err = errors.Join(fmt.Errorf("%s KVM_GET_API_VERSION: %w", path, ioctlErr), closeErr)
		return r
	}
	r.err = closeErr
	if version != kvmAPIVersion {
		r.err = errors.Join(fmt.Errorf("API KVM %d, esperada %d", version, kvmAPIVersion), closeErr)
	}
	r.detail = fmt.Sprintf("%s aberto em leitura e escrita, API %d", path, version)
	return r
}

func checkCgroups(path string) result {
	r := result{name: "Cgroups v2", detail: path}
	var stat unix.Statfs_t
	if err := unix.Statfs(path, &stat); err != nil {
		r.err = fmt.Errorf("consultar %s: %w", path, err)
	} else if stat.Type != unix.CGROUP2_SUPER_MAGIC {
		r.err = fmt.Errorf("%s não está montado como cgroup2", path)
	}
	return r
}

func checkTUN(path string) result {
	r := result{name: "TUN", detail: path + " aberto em leitura e escrita"}
	device, err := openDevice(path)
	if err != nil {
		r.err = err
		return r
	}
	r.err = device.Close()
	return r
}

func checkExecutable(name string) result {
	path, err := exec.LookPath(name)
	return result{name: name, detail: path, err: err}
}
