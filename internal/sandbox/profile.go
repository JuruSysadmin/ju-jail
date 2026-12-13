// Package sandbox owns the lifecycle of a local Firecracker guest.
package sandbox

import (
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"path/filepath"
	"time"

	"runner/internal/guest"
	"runner/internal/guestnet"
	"runner/internal/jailer"
)

type Spec struct {
	ID, BaseDir, Firecracker, Jailer, Kernel, RootFS string
	UID, GID                                         uint32
	VMMTimeout, BootTimeout, ShutdownTimeout         time.Duration
	Profile                                          Profile
	Resources                                        jailer.ResourceLimits
	TTL                                              time.Duration
	Egress                                           *EgressPolicy
	network                                          *guestnet.Lease
}

type EgressPolicy = guestnet.Policy

type NetworkConfig = guestnet.HostConfig

type Profile struct {
	kernel, rootFS digest
	vmm, jailer    string
	cpus           uint8
	memory         uint64
	agent          bool
	agentExec      bool
	agentFiles     bool
	agentStreams   bool
	agentNetwork   bool
}

// SupportsLocalAPI reports whether the manifest advertises the offline API's guest operations.
func (p Profile) SupportsLocalAPI() bool {
	return p.agentExec && p.agentFiles && p.agentStreams
}

func (p Profile) SupportsNetworking() bool {
	return p.agentNetwork
}

type digest struct {
	SHA256 string `json:"sha256"`
	Size   int64  `json:"size_bytes"`
}

func validSHA256(value string) bool {
	decoded, err := hex.DecodeString(value)
	return err == nil && len(decoded) == 32
}

// ReadProfile reads the approved, operator supplied manifest. The manifest
// itself must come from a trusted source, separate from the guest artifacts.
func ReadProfile(r io.Reader) (Profile, error) {
	var m struct {
		Configuration struct {
			Architecture  string `json:"architecture"`
			Firecracker   string `json:"firecracker_version"`
			Jailer        string `json:"jailer_version"`
			CPUs          uint8  `json:"vcpu_count"`
			Memory        uint64 `json:"memory_mib"`
			Networking    *bool  `json:"networking"`
			AgentProtocol uint16 `json:"guest_agent_protocol"`
			AgentExec     bool   `json:"guest_agent_exec"`
			AgentFiles    bool   `json:"guest_agent_files"`
			AgentStreams  bool   `json:"guest_agent_streams"`
			AgentNetwork  bool   `json:"guest_agent_network"`
		} `json:"configuration"`
		Artifacts []manifestArtifact `json:"artifacts"`
	}
	decoder := json.NewDecoder(r)
	if err := decoder.Decode(&m); err != nil {
		return Profile{}, fmt.Errorf("decode guest manifest: %w", err)
	}
	c := m.Configuration
	if c.Architecture != "x86_64" || c.Firecracker != "1.17.0" || c.Jailer != "1.17.0" ||
		!validCPUs(c.CPUs) || !validMemory(c.Memory) || c.Networking == nil {
		return Profile{}, errors.New("manifest does not match an approved guest profile")
	}
	if *c.Networking && !c.AgentNetwork {
		return Profile{}, errors.New("networked guest profile requires guest_agent_network")
	}
	if !validGuestCapabilities(c.AgentProtocol, c.AgentExec, c.AgentFiles || c.AgentNetwork) || (c.AgentStreams && !c.AgentFiles) {
		return Profile{}, errors.New("unsupported guest image protocol version")
	}
	p := Profile{cpus: c.CPUs, memory: c.Memory, agent: c.AgentProtocol != 0, agentExec: c.AgentExec, agentFiles: c.AgentFiles, agentStreams: c.AgentStreams, agentNetwork: c.AgentNetwork}
	return p.selectArtifacts(m.Artifacts)
}

func (p Profile) WithResources(cpus uint8, memoryMiB uint64) Profile {
	p.cpus = cpus
	p.memory = memoryMiB
	return p
}

func (p Profile) VCPUs() uint8 { return p.cpus }

func (p Profile) MemoryMiB() uint64 { return p.memory }

// BootArtifactBytes is the space for one private copy of the kernel and disk.
func (p Profile) BootArtifactBytes() uint64 {
	return uint64(p.kernel.Size + p.rootFS.Size) // #nosec G115 -- the manifest parser validates both sizes as positive and bounded.
}

func validCPUs(cpus uint8) bool {
	return cpus >= 1 && cpus <= 32
}

func validMemory(memoryMiB uint64) bool {
	return memoryMiB >= 128 && memoryMiB <= 32768 && memoryMiB%128 == 0
}

func validGuestCapabilities(protocol uint16, exec, needsExec bool) bool {
	return (protocol == guest.Version || protocol == 0 && !exec) && (!needsExec || exec)
}

type manifestArtifact struct {
	digest
	Role      string `json:"role"`
	Installed struct {
		Firecracker string `json:"firecracker"`
		Jailer      string `json:"jailer"`
	} `json:"installed_sha256"`
}

func (p Profile) selectArtifacts(artifacts []manifestArtifact) (Profile, error) {
	var derived digest
	seen := make(map[string]bool)
	for _, a := range artifacts {
		if seen[a.Role] {
			return Profile{}, fmt.Errorf("duplicate artifact role %q", a.Role)
		}
		seen[a.Role] = true
		switch a.Role {
		case "guest_kernel":
			p.kernel = a.digest
		case "ubuntu_boot_ext4":
			p.rootFS = a.digest
		case "ubuntu_guest_agent_ext4":
			derived = a.digest
		case "firecracker_and_jailer_release_archive":
			p.vmm, p.jailer = a.Installed.Firecracker, a.Installed.Jailer
		}
	}
	if p.agent != seen["ubuntu_guest_agent_ext4"] {
		return Profile{}, errors.New("guest agent protocol and derived rootfs must be declared together")
	}
	if p.agent {
		p.rootFS = derived
	}
	if !p.valid() {
		return Profile{}, errors.New("manifest is missing supported artifact sizes or digests")
	}
	return p, nil
}

func (p Profile) valid() bool {
	return validCPUs(p.cpus) && validMemory(p.memory) &&
		p.kernel.Size > 0 && p.kernel.Size <= 128<<20 &&
		p.rootFS.Size == 1<<30 && validSHA256(p.kernel.SHA256) && validSHA256(p.rootFS.SHA256) &&
		validSHA256(p.vmm) && validSHA256(p.jailer)
}

func (s Spec) validate() error {
	if !s.Profile.valid() {
		return errors.New("invalid guest profile")
	}
	if err := jailer.ValidateIdentity(s.ID, s.UID, s.GID); err != nil {
		return err
	}
	if s.BootTimeout <= 0 || s.VMMTimeout <= 0 || s.ShutdownTimeout <= 0 {
		return errors.New("first boot timeouts must be positive")
	}
	for _, path := range []string{s.Kernel, s.RootFS, s.Firecracker, s.Jailer, s.BaseDir} {
		if !filepath.IsAbs(path) || filepath.Clean(path) != path {
			return fmt.Errorf("requires canonical absolute path: %q", path)
		}
	}
	if name := filepath.Base(s.Firecracker); name == "vmlinux" || name == "rootfs.ext4" {
		return fmt.Errorf("firecracker name conflicts with a guest artifact: %q", name)
	}
	// ID, identity and executable/base ownership are validated by jailer
	// before it reserves the workspace.
	return nil
}
