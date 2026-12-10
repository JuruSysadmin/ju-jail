package jailer

import (
	"errors"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"time"
)

const unifiedMount = "/sys/fs/cgroup"

// ResourceLimits describes host limits. TaskLimit counts host tasks,
// including VMM threads. SwapBytes may be zero to prohibit swap.
type ResourceLimits struct {
	CPUQuota, CPUPeriod    time.Duration
	MemoryBytes, SwapBytes uint64
	TaskLimit              uint32
}

// ResourcePolicy is assembled by the operator's runtime configuration.
// It binds limits to a delegated root without exposing the leaf layout.
type ResourcePolicy struct {
	root   string
	limits ResourceLimits
}

// NewResourcePolicy validates configuration without acquiring resources.
// Start verifies the delegation and applied limits against the kernel.
func NewResourcePolicy(root string, limits ResourceLimits) (ResourcePolicy, error) {
	if root == "" {
		return ResourcePolicy{}, errors.New("a delegated cgroup root is required")
	}
	p := ResourcePolicy{root: root, limits: limits}
	if err := p.validate(); err != nil {
		return ResourcePolicy{}, err
	}
	return p, nil
}

func (p ResourcePolicy) validate() error {
	if p == (ResourcePolicy{}) {
		return nil
	}
	if err := p.validateRoot(); err != nil {
		return err
	}
	return p.limits.validate()
}

func (p ResourcePolicy) validateRoot() error {
	rel, err := filepath.Rel(unifiedMount, p.root)
	if err != nil || rel == "." || !filepath.IsLocal(rel) || filepath.Clean(p.root) != p.root {
		return errors.New("delegated root must be a canonical subdirectory of /sys/fs/cgroup")
	}
	return nil
}

// ValidateGuestMemory requires a finite host limit above guest RAM. Actual
// overhead depends on the VMM, devices and ancestor limits.
func (p ResourcePolicy) ValidateGuestMemory(guestBytes uint64) error {
	if p.root == "" {
		return errors.New("sandbox requires a delegated cgroup resource policy")
	}
	if p.limits.MemoryBytes <= guestBytes {
		return errors.New("host memory limit must exceed guest RAM to allow VMM overhead")
	}
	return nil
}

func (l ResourceLimits) validate() error {
	if l.CPUPeriod < time.Millisecond || l.CPUPeriod > time.Second || l.CPUQuota < time.Millisecond ||
		l.CPUQuota%time.Microsecond != 0 || l.CPUPeriod%time.Microsecond != 0 {
		return errors.New("CPU quota must be at least 1ms and period must be 1ms to 1s, in whole microseconds")
	}
	pageSize := os.Getpagesize()
	if pageSize <= 0 {
		return errors.New("could not determine system page size")
	}
	page := uint64(pageSize)
	if l.MemoryBytes == 0 || l.MemoryBytes > math.MaxInt64 || l.SwapBytes > math.MaxInt64 ||
		l.MemoryBytes%page != 0 || l.SwapBytes%page != 0 {
		return fmt.Errorf("memory and swap limits must be finite multiples of %d bytes, with memory positive", page)
	}
	if l.TaskLimit == 0 || l.TaskLimit > math.MaxInt32 {
		return errors.New("host task limit must be positive and fit in a signed 32-bit integer")
	}
	return nil
}
