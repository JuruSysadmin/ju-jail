package sandbox

import (
	"context"
	"errors"
	"fmt"
	"math"
	"math/bits"
	"net/netip"
	"runtime"
	"slices"
	"sync"
	"time"

	"runner/internal/guestnet"
	"runner/internal/jailer"
)

type Capacity struct {
	MaxSandboxes                   int
	CPUMillicores, HostMemoryBytes uint64
	DefaultTTL, MaxTTL             time.Duration
	Network                        *NetworkConfig
}

// CapacityError reports which configured budget rejected a request.
type CapacityError struct {
	Resource string
}

func (e *CapacityError) Error() string { return "sandbox capacity exhausted: " + e.Resource }

var (
	ErrSandboxExists = errors.New("sandbox ID is already reserved")
	ErrTTLExpired    = errors.New("sandbox TTL expired during provisioning")
)

type resourceCharge struct {
	cpu, memory uint64
}

type reservation struct {
	id       string
	charge   resourceCharge
	deadline time.Time
	handle   *Sandbox
	timer    *time.Timer
	released chan struct{}

	instanceUsers   int
	cleanupComplete bool
	networkBlock    netip.Prefix
}

// launchSandbox allows tests to drive the real admission and expiry flow
// while controlling the one boundary that would otherwise require KVM.
type launchSandbox func(context.Context, Spec, jailer.ResourcePolicy, func()) (*Sandbox, Evidence, error)

// Manager is the local admission authority for one delegated cgroup root.
// Its lock covers only ledger and timer bookkeeping.
type Manager struct {
	root     string
	capacity Capacity
	launch   launchSandbox
	mu       sync.Mutex
	entries  map[string]*reservation
	used     resourceCharge
}

func NewManager(delegated string, capacity Capacity) (*Manager, error) {
	if runtime.GOARCH != "amd64" {
		return nil, errors.New("first boot profile requires Linux x86_64")
	}
	if err := capacity.validate(); err != nil {
		return nil, err
	}
	if err := jailer.CheckCapacity(delegated, capacity.CPUMillicores, capacity.HostMemoryBytes); err != nil {
		return nil, err
	}
	return newManager(delegated, capacity, start), nil
}

func newManager(root string, capacity Capacity, launch launchSandbox) *Manager {
	if capacity.Network != nil {
		network := *capacity.Network
		network.Deny = slices.Clone(network.Deny)
		capacity.Network = &network
	}
	return &Manager{root: root, capacity: capacity, launch: launch, entries: make(map[string]*reservation)}
}

func (c Capacity) validate() error {
	if c.MaxSandboxes <= 0 || c.CPUMillicores == 0 || c.HostMemoryBytes == 0 {
		return errors.New("sandbox count, CPU and host memory budgets must be positive")
	}
	if c.DefaultTTL <= 0 || c.MaxTTL < c.DefaultTTL {
		return errors.New("default TTL must be positive and no greater than maximum TTL")
	}
	if c.Network != nil {
		return c.Network.Validate()
	}
	return nil
}

func chargeFor(l jailer.ResourceLimits) (resourceCharge, error) {
	quota, period := l.CPUQuota.Microseconds(), l.CPUPeriod.Microseconds()
	if quota <= 0 || period <= 0 {
		return resourceCharge{}, errors.New("CPU quota and period must be positive")
	}
	hi, lo := bits.Mul64(uint64(quota), 1000)
	denominator := uint64(period)
	if hi >= denominator {
		return resourceCharge{}, errors.New("CPU quota overflows millicores")
	}
	millis, rem := bits.Div64(hi, lo, denominator)
	if rem != 0 {
		if millis == math.MaxUint64 {
			return resourceCharge{}, errors.New("rounded CPU quota overflows millicores")
		}
		millis++
	}
	return resourceCharge{cpu: millis, memory: l.MemoryBytes}, nil
}

func (m *Manager) reserve(ctx context.Context, id string, charge resourceCharge, ttl time.Duration, network bool) (*reservation, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if m.entries[id] != nil {
		return nil, fmt.Errorf("%w: %s", ErrSandboxExists, id)
	}
	if len(m.entries) >= m.capacity.MaxSandboxes {
		return nil, &CapacityError{Resource: "sandboxes"}
	}
	// Compare against remaining capacity before adding, so the ledger
	// cannot wrap even when the operator supplies a maximal budget.
	if charge.cpu > m.capacity.CPUMillicores-m.used.cpu {
		return nil, &CapacityError{Resource: "CPU"}
	}
	if charge.memory > m.capacity.HostMemoryBytes-m.used.memory {
		return nil, &CapacityError{Resource: "host memory"}
	}
	block, err := m.networkBlock(network)
	if err != nil {
		return nil, err
	}
	lease := &reservation{
		id: id, charge: charge, deadline: time.Now().Add(ttl),
		released: make(chan struct{}), instanceUsers: 1, networkBlock: block,
	}
	m.entries[id] = lease
	m.used.cpu += charge.cpu
	m.used.memory += charge.memory
	return lease, nil
}

// Called with mu held. Leases remain attached to entries through Released.
func (m *Manager) networkBlock(enabled bool) (netip.Prefix, error) {
	if !enabled {
		return netip.Prefix{}, nil
	}
	taken := make(map[netip.Prefix]bool, len(m.entries))
	for _, entry := range m.entries {
		taken[entry.networkBlock] = true
	}
	for n := range m.capacity.Network.Blocks() {
		block := m.capacity.Network.Block(n)
		if !taken[block] {
			return block, nil
		}
	}
	return netip.Prefix{}, &CapacityError{Resource: "network addresses"}
}

func (m *Manager) validateEgress(spec Spec) error {
	if spec.Egress == nil {
		return nil
	}
	if m.capacity.Network == nil || !spec.Profile.agentNetwork {
		return errors.New("sandbox egress requires a network-enabled host and guest profile")
	}
	return spec.Egress.Validate(*m.capacity.Network)
}

// Start admits and provisions a sandbox. A returned handle with an error
// remains registered until the supervisor confirms full release.
func (m *Manager) Start(ctx context.Context, spec Spec) (*Sandbox, Evidence, error) {
	if err := spec.validate(); err != nil {
		return nil, Evidence{}, err
	}
	if err := m.validateEgress(spec); err != nil {
		return nil, Evidence{}, err
	}
	ttl := spec.TTL
	if ttl == 0 {
		ttl = m.capacity.DefaultTTL
	}
	if ttl < 0 || ttl > m.capacity.MaxTTL {
		return nil, Evidence{}, errors.New("sandbox TTL outside configured range")
	}
	policy, err := jailer.NewResourcePolicy(m.root, spec.Resources)
	if err != nil {
		return nil, Evidence{}, err
	}
	if err := policy.ValidateGuestMemory(spec.Profile.memory << 20); err != nil {
		return nil, Evidence{}, err
	}
	charge, err := chargeFor(spec.Resources)
	if err != nil {
		return nil, Evidence{}, err
	}
	lease, err := m.reserve(ctx, spec.ID, charge, ttl, spec.Egress != nil)
	if err != nil {
		return nil, Evidence{}, err
	}
	if spec.Egress != nil {
		egress := *spec.Egress
		egress.Allow = slices.Clone(egress.Allow)
		spec.network = &guestnet.Lease{Block: lease.networkBlock, Host: *m.capacity.Network, Policy: egress}
	}
	return m.provision(ctx, spec, policy, lease)
}

func (m *Manager) provision(ctx context.Context, spec Spec, policy jailer.ResourcePolicy, r *reservation) (*Sandbox, Evidence, error) {
	startup, cancel := context.WithDeadlineCause(ctx, r.deadline, ErrTTLExpired)
	defer cancel()
	s, evidence, err := m.launch(startup, spec, policy, func() { m.release(r) })
	if cause := context.Cause(startup); cause != nil {
		cause = errors.Join(startup.Err(), cause)
		if s != nil && err == nil {
			s, evidence, err = s.rollback(startup, evidence, cause)
		} else {
			err = errors.Join(err, cause)
		}
	}
	m.finishProvision(r, s)
	return s, evidence, err
}

func (m *Manager) finishProvision(r *reservation, s *Sandbox) {
	m.mu.Lock()
	defer m.mu.Unlock()
	r.instanceUsers--
	if s != nil {
		s.released = r.released
		s.execDeadline = r.deadline
		s.holdGuestRequest = func() func() { return m.holdGuestRequest(r) }
	}
	if s == nil || r.cleanupComplete {
		// A nil handle confirms that nothing remains owned. An early
		// release may have happened before provision stopped using the ID.
		m.drop(r)
		return
	}
	r.handle = s
	// Expiry initiates one bounded Stop independently of the request.
	// The handle stays indexed until release, even if cleanup fails.
	r.timer = time.AfterFunc(time.Until(r.deadline), s.expirationStop)
}

func (m *Manager) release(r *reservation) {
	m.mu.Lock()
	defer m.mu.Unlock()
	r.cleanupComplete = true
	if r.instanceUsers == 0 {
		m.drop(r)
	}
}

// Prevent reuse of the instance socket while guest shutdown or operation
// I/O is in flight. Both may hold a reference during Stop.
func (m *Manager) holdGuestRequest(r *reservation) func() {
	m.mu.Lock()
	defer m.mu.Unlock()
	if r.cleanupComplete || m.entries[r.id] != r {
		return nil
	}
	r.instanceUsers++
	return func() {
		m.mu.Lock()
		defer m.mu.Unlock()
		r.instanceUsers--
		if r.cleanupComplete && r.instanceUsers == 0 {
			m.drop(r)
		}
	}
}

// Called with mu held.
func (m *Manager) drop(r *reservation) {
	if m.entries[r.id] != r {
		return
	}
	if r.timer != nil {
		r.timer.Stop()
	}
	r.handle = nil
	delete(m.entries, r.id)
	m.used.cpu -= r.charge.cpu
	m.used.memory -= r.charge.memory
	// Publish completion only after both capacity and ID are available.
	close(r.released)
}

// Lookup retrieves an owned handle after handoff, including pending cleanup.
// Provisioning whose handle is not yet available still reserves capacity.
func (m *Manager) Lookup(id string) (*Sandbox, bool) {
	m.mu.Lock()
	defer m.mu.Unlock()
	r := m.entries[id]
	if r == nil || r.handle == nil {
		return nil, false
	}
	return r.handle, true
}
