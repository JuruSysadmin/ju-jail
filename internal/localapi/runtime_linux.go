package localapi

import (
	"context"
	jsonv2 "encoding/json/v2"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/netip"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"golang.org/x/sys/unix"

	"runner/internal/access"
	"runner/internal/jailer"
	"runner/internal/sandbox"
)

const (
	maxInstances    = 16
	workerCgroup    = "runner"
	stateDirectory  = ".http-state"
	hostMemOverhead = 256 << 20
)

// TemplateConfig is one operator-approved guest image and resource envelope.
type TemplateConfig struct {
	ID           string `json:"id"`
	Manifest     string `json:"manifest"`
	Kernel       string `json:"kernel"`
	RootFS       string `json:"rootfs"`
	VCPUCount    uint8  `json:"vcpu_count"`
	MemoryMiB    uint64 `json:"memory_mib"`
	MaxVCPUCount uint8  `json:"max_vcpu_count"`
	MaxMemoryMiB uint64 `json:"max_memory_mib"`
	Networking   bool   `json:"networking"`
}

type loadedTemplate struct {
	ID           string
	Profile      sandbox.Profile
	Kernel       string
	RootFS       string
	VCPUCount    uint8
	MemoryMiB    uint64
	MaxVCPUCount uint8
	MaxMemoryMiB uint64
	Networking   bool
	Egress       *sandbox.EgressPolicy
}

// NetworkConfig is the operator uplink, address pool, and default egress policy.
type NetworkConfig struct {
	Pool   string   `json:"pool"`
	Uplink string   `json:"uplink"`
	Deny   []string `json:"deny,omitempty"`
	DNS    string   `json:"dns"`
	Allow  []string `json:"allow"`
}

// SupervisorConfig selects operator-owned templates and a dedicated sandbox pool.
type SupervisorConfig struct {
	AuthMode         string           `json:"auth_mode"`
	AccessPrincipals []access.Binding `json:"access_principals,omitempty"`
	Socket           string           `json:"socket"`
	Workspace        string           `json:"workspace"`
	Cgroup           string           `json:"cgroup"`
	Templates        []TemplateConfig `json:"templates"`
	Firecracker      string           `json:"firecracker"`
	Jailer           string           `json:"jailer"`
	FrontendUID      uint32           `json:"frontend_uid"`
	FrontendGID      uint32           `json:"frontend_gid"`
	GuestUID         uint32           `json:"guest_uid"`
	GuestGID         uint32           `json:"guest_gid"`
	MaxSandboxes     int              `json:"max_sandboxes"`
	DefaultTTL       int              `json:"default_ttl_seconds"`
	MaxTTL           int              `json:"max_ttl_seconds"`
	Network          *NetworkConfig   `json:"network,omitempty"`
	R2               *r2Config        `json:"r2,omitempty"`
}

// ServeSupervisor owns the only Manager for the configured workspace and cgroup.
func ServeSupervisor(ctx context.Context, cfg SupervisorConfig, logger *slog.Logger) error {
	return serveSupervisor(ctx, cfg, logger, func() {})
}

func serveSupervisor(ctx context.Context, cfg SupervisorConfig, logger *slog.Logger, onReady func()) (failure error) {
	if os.Geteuid() != 0 {
		return errors.New("supervisor must run with the privileges required by jailer")
	}
	if err := cfg.validate(); err != nil {
		return err
	}
	cgroup, err := lockCgroup(cfg.Cgroup)
	if err != nil {
		return fmt.Errorf("lock delegated cgroup: %w", err)
	}
	defer func() { failure = errors.Join(failure, cgroup.Close()) }()
	records, err := openWorkspaceLedger(cfg.Workspace)
	if err != nil {
		return fmt.Errorf("open supervisor state: %w", err)
	}
	defer func() { failure = errors.Join(failure, records.close()) }()
	if err := cfg.checkEmpty(); err != nil {
		return fmt.Errorf("supervisor startup requires reconciled resources: %w", err)
	}
	api, err := cfg.newSupervisor(records, logger)
	if err != nil {
		return err
	}
	if cfg.R2 != nil {
		objects, err := cfg.R2.open()
		if err != nil {
			return err
		}
		api.transfers, err = openTransfers(filepath.Join(cfg.Workspace, stateDirectory, "r2"), objects, logger)
		if err != nil {
			return fmt.Errorf("open transfer reservations: %w", err)
		}
	}
	listener, err := listenPrivate(ctx, cfg.Socket, cfg.FrontendUID, cfg.FrontendGID)
	if err != nil {
		return err
	}
	if api.transfers != nil {
		cleanup, cancel := context.WithCancel(ctx)
		done := make(chan struct{})
		go func() {
			defer close(done)
			api.transfers.cleanup(cleanup)
		}()
		defer func() {
			cancel()
			<-done
			last, end := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
			defer end()
			api.transfers.sweep(last, true)
		}()
	}
	api.ready.Store(true)
	onReady()
	err = serveHTTP(ctx, listener, api.handler(), api.quiesce, logger, nil)
	shutdown, cancel := context.WithTimeout(context.WithoutCancel(ctx), 30*time.Second)
	defer cancel()
	return errors.Join(err, api.stopOwned(shutdown))
}

func lockCgroup(path string) (*os.File, error) {
	fd, err := unix.Open(path, unix.O_DIRECTORY|unix.O_NOFOLLOW|unix.O_RDONLY|unix.O_CLOEXEC, 0)
	if err != nil {
		return nil, err
	}
	file := os.NewFile(uintptr(fd), path)
	if err := unix.Flock(fd, unix.LOCK_EX|unix.LOCK_NB); err != nil {
		return nil, errors.Join(err, file.Close())
	}
	return file, nil
}

func (cfg SupervisorConfig) validLimits() bool {
	return cfg.MaxSandboxes >= 1 && cfg.MaxSandboxes <= maxInstances && cfg.DefaultTTL >= 1 &&
		cfg.MaxTTL >= cfg.DefaultTTL && cfg.MaxTTL <= 86400
}

func (cfg SupervisorConfig) validate() error {
	switch cfg.AuthMode {
	case access.ModeLocal:
		if len(cfg.AccessPrincipals) != 0 {
			return errors.New("local authentication mode does not accept Access principals")
		}
	case access.ModeCloudflare:
		if err := access.ValidateBindings(cfg.AccessPrincipals); err != nil {
			return fmt.Errorf("invalid Access principals: %w", err)
		}
	default:
		return errors.New("supervisor requires an explicit local or cloudflare-access authentication mode")
	}
	if cfg.FrontendUID == cfg.GuestUID || cfg.FrontendGID == cfg.GuestGID {
		return errors.New("frontend and guest require distinct non-root UIDs and GIDs")
	}
	if err := errors.Join(jailer.ValidateIdentity("frontend", cfg.FrontendUID, cfg.FrontendGID),
		jailer.ValidateIdentity("guest", cfg.GuestUID, cfg.GuestGID)); err != nil {
		return err
	}
	if !cfg.validLimits() {
		return errors.New("invalid sandbox count or TTL")
	}
	if cfg.Network != nil {
		if _, err := cfg.networkCapacity(); err != nil {
			return err
		}
		if _, err := cfg.defaultEgress(); err != nil {
			return err
		}
	}
	return cfg.checkPaths()
}

func validTemplateEnvelope(tmpl TemplateConfig) bool {
	return tmpl.VCPUCount >= 1 && tmpl.MaxVCPUCount >= tmpl.VCPUCount && tmpl.MaxVCPUCount <= 32 &&
		tmpl.MemoryMiB >= 128 && tmpl.MaxMemoryMiB >= tmpl.MemoryMiB && tmpl.MaxMemoryMiB <= 32768 &&
		tmpl.MemoryMiB%128 == 0 && tmpl.MaxMemoryMiB%128 == 0
}

func canonicalPath(path string) bool {
	return filepath.IsAbs(path) && filepath.Clean(path) == path
}

func (cfg SupervisorConfig) validateTemplates() error {
	seen := make(map[string]bool, len(cfg.Templates))
	for _, tmpl := range cfg.Templates {
		if !templateIDPattern.MatchString(tmpl.ID) || seen[tmpl.ID] {
			return errors.New("template ids must be unique and match ^[a-z][a-z0-9_-]{0,63}$")
		}
		seen[tmpl.ID] = true
		if !validTemplateEnvelope(tmpl) {
			return errors.New("invalid template resource envelope")
		}
		if tmpl.Networking && cfg.Network == nil {
			return errors.New("networked templates require supervisor network configuration")
		}
		for _, path := range []string{tmpl.Manifest, tmpl.Kernel, tmpl.RootFS} {
			if !canonicalPath(path) {
				return errors.New("operator paths must be canonical and absolute")
			}
		}
	}
	return nil
}

func (cfg SupervisorConfig) checkArtifacts() error {
	paths := []string{cfg.Firecracker, cfg.Jailer}
	for _, tmpl := range cfg.Templates {
		paths = append(paths, tmpl.Manifest, tmpl.Kernel, tmpl.RootFS)
	}
	for _, path := range paths {
		info, err := os.Lstat(path)
		if err != nil {
			return fmt.Errorf("inspect operator artifact: %w", err)
		}
		if !info.Mode().IsRegular() {
			return errors.New("operator artifacts must be regular files")
		}
	}
	return nil
}

func (cfg SupervisorConfig) checkPaths() error {
	if len(cfg.Templates) < 1 || len(cfg.Templates) > 32 {
		return errors.New("supervisor requires between 1 and 32 templates")
	}
	if err := cfg.validateTemplates(); err != nil {
		return err
	}
	for _, path := range []string{cfg.Workspace, cfg.Cgroup, cfg.Firecracker, cfg.Jailer} {
		if !canonicalPath(path) {
			return errors.New("operator paths must be canonical and absolute")
		}
	}
	vmm := jailer.Config{ID: strings.Repeat("a", 27), BaseDir: cfg.Workspace, FirecrackerPath: cfg.Firecracker}
	if len(vmm.SocketPath()) >= len(unix.RawSockaddrUnix{}.Path) {
		return errors.New("workspace path leaves insufficient room for the jailed sockets")
	}
	if err := cfg.checkArtifacts(); err != nil {
		return err
	}
	return checkSocketPath(cfg.Socket)
}

func openWorkspaceLedger(workspace string) (*ledger, error) {
	path := filepath.Join(workspace, stateDirectory)
	if err := checkSocketPath(path); err != nil {
		return nil, err
	}
	if err := checkPrivateDirectory(workspace); err != nil {
		return nil, err
	}
	if err := os.Mkdir(path, 0o700); err != nil && !errors.Is(err, os.ErrExist) {
		return nil, err
	}
	if err := checkPrivateDirectory(path); err != nil {
		return nil, err
	}
	return openLedger(path)
}

func checkPrivateDirectory(path string) error {
	var st unix.Stat_t
	if err := unix.Lstat(path, &st); err != nil {
		return err
	}
	if st.Mode&unix.S_IFMT != unix.S_IFDIR || int(st.Uid) != os.Geteuid() || st.Mode&0o077 != 0 {
		return errors.New("supervisor state requires a private directory owned by the supervisor")
	}
	return nil
}

func (cfg SupervisorConfig) checkEmpty() error {
	files, err := os.ReadDir(cfg.Workspace)
	if err != nil {
		return err
	}
	for _, file := range files {
		if file.Name() != stateDirectory && (file.Name() != ".socket-generation" || !file.Type().IsRegular()) {
			return errors.New("workspace still contains instance resources")
		}
	}
	groups, err := os.ReadDir(cfg.Cgroup)
	if err != nil {
		return err
	}
	for _, group := range groups {
		if group.IsDir() && group.Name() != workerCgroup {
			return errors.New("delegated cgroup still contains instance groups")
		}
	}
	procs, err := os.ReadFile(filepath.Join(cfg.Cgroup, workerCgroup, "cgroup.procs")) // #nosec G304 -- operator-supplied dedicated cgroup path.
	if err != nil {
		return err
	}
	for _, pid := range strings.Fields(string(procs)) {
		if pid == strconv.Itoa(os.Getpid()) {
			return nil
		}
	}
	return errors.New("supervisor must belong to the delegated runner subgroup")
}

func (cfg SupervisorConfig) newSupervisor(records *ledger, logger *slog.Logger) (*supervisor, error) {
	templates, err := cfg.loadTemplates()
	if err != nil {
		return nil, err
	}
	var maxVCPU uint8
	var maxMemory uint64
	for _, tmpl := range templates {
		if tmpl.MaxVCPUCount > maxVCPU {
			maxVCPU = tmpl.MaxVCPUCount
		}
		if tmpl.MaxMemoryMiB > maxMemory {
			maxMemory = tmpl.MaxMemoryMiB
		}
	}
	perSandboxHost := maxMemory<<20 + hostMemOverhead
	capacity := sandbox.Capacity{
		MaxSandboxes:    cfg.MaxSandboxes,
		CPUMillicores:   uint64(cfg.MaxSandboxes) * uint64(maxVCPU) * 1000, // #nosec G115 -- validated maximum of sixteen instances.
		HostMemoryBytes: uint64(cfg.MaxSandboxes) * perSandboxHost,         // #nosec G115 -- validated maximum of sixteen instances.
		DefaultTTL:      time.Duration(cfg.DefaultTTL) * time.Second, MaxTTL: time.Duration(cfg.MaxTTL) * time.Second,
	}
	if cfg.Network != nil {
		network, err := cfg.networkCapacity()
		if err != nil {
			return nil, err
		}
		capacity.Network = network
	}
	manager, err := sandbox.NewManager(cfg.Cgroup, capacity)
	if err != nil {
		return nil, err
	}
	return cfg.bindManager(templates, manager, records, logger), nil
}

func (cfg SupervisorConfig) loadTemplates() (map[string]loadedTemplate, error) {
	out := make(map[string]loadedTemplate, len(cfg.Templates))
	for _, tmpl := range cfg.Templates {
		profile, err := readProfile(tmpl.Manifest)
		if err != nil {
			return nil, fmt.Errorf("template %q: %w", tmpl.ID, err)
		}
		if !profile.SupportsLocalAPI() {
			return nil, fmt.Errorf("template %q must support exec, files and streaming", tmpl.ID)
		}
		if tmpl.Networking && !profile.SupportsNetworking() {
			return nil, fmt.Errorf("template %q requires a guest image with guest_agent_network", tmpl.ID)
		}
		if tmpl.Networking && cfg.Network == nil {
			return nil, fmt.Errorf("template %q requires supervisor network configuration", tmpl.ID)
		}
		loaded := loadedTemplate{
			ID: tmpl.ID, Profile: profile, Kernel: tmpl.Kernel, RootFS: tmpl.RootFS,
			VCPUCount: tmpl.VCPUCount, MemoryMiB: tmpl.MemoryMiB,
			MaxVCPUCount: tmpl.MaxVCPUCount, MaxMemoryMiB: tmpl.MaxMemoryMiB,
			Networking: tmpl.Networking,
		}
		if tmpl.Networking {
			egress, err := cfg.defaultEgress()
			if err != nil {
				return nil, fmt.Errorf("template %q: %w", tmpl.ID, err)
			}
			loaded.Egress = egress
		}
		out[tmpl.ID] = loaded
	}
	return out, nil
}

func (cfg SupervisorConfig) networkCapacity() (*sandbox.NetworkConfig, error) {
	if cfg.Network == nil {
		return nil, errors.New("network configuration is required")
	}
	pool, err := netip.ParsePrefix(cfg.Network.Pool)
	if err != nil {
		return nil, fmt.Errorf("invalid network pool: %w", err)
	}
	deny, err := parsePrefixes(cfg.Network.Deny)
	if err != nil {
		return nil, err
	}
	network := &sandbox.NetworkConfig{Pool: pool, Uplink: cfg.Network.Uplink, Deny: deny}
	if err := network.Validate(); err != nil {
		return nil, err
	}
	return network, nil
}

func (cfg SupervisorConfig) defaultEgress() (*sandbox.EgressPolicy, error) {
	if cfg.Network == nil {
		return nil, errors.New("network configuration is required")
	}
	dns, err := netip.ParseAddr(cfg.Network.DNS)
	if err != nil || !dns.Is4() {
		return nil, errors.New("network dns must be an IPv4 address")
	}
	allow, err := parsePrefixes(cfg.Network.Allow)
	if err != nil {
		return nil, err
	}
	host, err := cfg.networkCapacity()
	if err != nil {
		return nil, err
	}
	policy := sandbox.EgressPolicy{Allow: allow, DNS: dns}
	if err := policy.Validate(*host); err != nil {
		return nil, err
	}
	return &policy, nil
}

func parsePrefixes(values []string) ([]netip.Prefix, error) {
	out := make([]netip.Prefix, 0, len(values))
	for _, value := range values {
		prefix, err := netip.ParsePrefix(value)
		if err != nil {
			return nil, fmt.Errorf("invalid network prefix %q: %w", value, err)
		}
		out = append(out, prefix)
	}
	return out, nil
}

func readProfile(path string) (sandbox.Profile, error) {
	data, err := readOperatorFile(path, 128<<10)
	if err != nil {
		return sandbox.Profile{}, err
	}
	return sandbox.ReadProfile(strings.NewReader(string(data)))
}

// ReadSupervisorConfig reads the bounded root-owned configuration file.
func ReadSupervisorConfig(path string) (SupervisorConfig, error) {
	data, err := readOperatorFile(path, 16<<10)
	if err != nil {
		return SupervisorConfig{}, err
	}
	var cfg SupervisorConfig
	if err := jsonv2.Unmarshal(data, &cfg, jsonv2.RejectUnknownMembers(true)); err != nil {
		return SupervisorConfig{}, errors.New("invalid supervisor configuration")
	}
	return cfg, nil
}

func readOperatorFile(path string, limit int64) ([]byte, error) {
	if !filepath.IsAbs(path) || filepath.Clean(path) != path {
		return nil, errors.New("operator file requires a canonical absolute path")
	}
	fd, err := unix.Open(path, unix.O_RDONLY|unix.O_NOFOLLOW|unix.O_CLOEXEC|unix.O_NONBLOCK, 0)
	if err != nil {
		return nil, err
	}
	f := os.NewFile(uintptr(fd), path)
	var info unix.Stat_t
	if err := unix.Fstat(fd, &info); err != nil {
		return nil, errors.Join(err, f.Close())
	}
	if info.Uid != 0 || info.Mode&unix.S_IFMT != unix.S_IFREG || info.Mode&0o022 != 0 || info.Size > limit {
		return nil, errors.Join(errors.New("operator file must be a small root-owned regular file"), f.Close())
	}
	data, err := io.ReadAll(io.LimitReader(f, limit+1))
	if int64(len(data)) > limit {
		err = errors.Join(err, errors.New("operator file exceeds limit"))
	}
	return data, errors.Join(err, f.Close())
}

func (cfg SupervisorConfig) bindManager(templates map[string]loadedTemplate, m *sandbox.Manager, records *ledger, logger *slog.Logger) *supervisor {
	principals := make(map[string]access.Principal, len(cfg.AccessPrincipals))
	for _, binding := range cfg.AccessPrincipals {
		principals[binding.ServiceIdentity] = access.Principal{
			ID: binding.Principal.ID, Scopes: append([]access.Scope(nil), binding.Principal.Scopes...),
		}
	}
	return &supervisor{
		records: records, templates: templates, maxTTL: cfg.MaxTTL, authMode: cfg.AuthMode, principals: principals, logger: logger,
		lookup: func(id string) (session, bool) {
			s, ok := m.Lookup(id)
			if !ok {
				return nil, false
			}
			return s, true
		},
		start: func(ctx context.Context, id string, launch launchSpec) (time.Time, error) {
			s, _, err := m.Start(ctx, cfg.spec(templates[launch.TemplateID], id, launch))
			if err != nil {
				return time.Time{}, err
			}
			expires, _ := s.Status()
			return expires.UTC(), nil
		},
	}
}

func (cfg SupervisorConfig) spec(tmpl loadedTemplate, id string, launch launchSpec) sandbox.Spec {
	hostMemory := launch.MemoryMiB<<20 + hostMemOverhead
	spec := sandbox.Spec{
		ID: id, TTL: time.Duration(launch.TTL) * time.Second,
		Profile: tmpl.Profile.WithResources(launch.VCPUs, launch.MemoryMiB),
		BaseDir: cfg.Workspace,
		Kernel:  tmpl.Kernel, RootFS: tmpl.RootFS, Jailer: cfg.Jailer, Firecracker: cfg.Firecracker,
		UID: cfg.GuestUID, GID: cfg.GuestGID,
		VMMTimeout: 15 * time.Second, BootTimeout: 90 * time.Second, ShutdownTimeout: 5 * time.Second,
		Resources: jailer.ResourceLimits{
			CPUQuota: time.Duration(launch.VCPUs) * 100 * time.Millisecond, CPUPeriod: 100 * time.Millisecond,
			MemoryBytes: hostMemory, TaskLimit: 64,
		},
	}
	if tmpl.Egress != nil {
		egress := *tmpl.Egress
		egress.Allow = append([]netip.Prefix(nil), tmpl.Egress.Allow...)
		spec.Egress = &egress
	}
	return spec
}

func (s *supervisor) stopOwned(ctx context.Context) error {
	results := make(chan error, maxInstances)
	count := 0
	for _, id := range s.records.ids() {
		if instance, ok := s.lookup(id); ok {
			count++
			go func() {
				exit, err := instance.Stop(ctx)
				if !exit.Released {
					err = errors.Join(err, errors.New("sandbox cleanup remains incomplete"))
				}
				results <- err
			}()
		}
	}
	var failure error
	for range count {
		failure = errors.Join(failure, <-results)
	}
	return failure
}
