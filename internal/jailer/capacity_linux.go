package jailer

import (
	"errors"
	"fmt"
	"math/bits"
	"os"
	"path/filepath"
	"strconv"
	"strings"
)

// CheckCapacity verifies the configured budget against observable hard
// ancestor limits without modifying cgroups. It does not reserve capacity
// from unrelated processes sharing an ancestor.
func CheckCapacity(delegated string, cpuMillis, memory uint64) (err error) {
	if err := (ResourcePolicy{root: delegated}).validateRoot(); err != nil {
		return err
	}
	if err := validateDelegation(delegated); err != nil {
		return err
	}
	root, err := os.OpenRoot(unifiedMount)
	if err != nil {
		return fmt.Errorf("open cgroup hierarchy: %w", err)
	}
	defer func() { err = errors.Join(err, root.Close()) }()
	relative, err := filepath.Rel(unifiedMount, delegated)
	if err != nil {
		return err
	}
	configured, err := root.OpenRoot(relative)
	if err != nil {
		return fmt.Errorf("open delegated cgroup root: %w", err)
	}
	if err := errors.Join(checkDelegatedParent(configured), configured.Close()); err != nil {
		return err
	}
	return checkAncestorBudgets(root, relative, cpuMillis, memory)
}

func checkAncestorBudgets(root *os.Root, group string, cpuMillis, memory uint64) error {
	for {
		if err := checkLimit(root, group, "cpu.max", func(s string) (bool, error) {
			return cpuWithinLimit(cpuMillis, s)
		}); err != nil {
			return err
		}
		if err := checkLimit(root, group, "memory.max", func(s string) (bool, error) {
			if s == "max" {
				return true, nil
			}
			maxBytes, err := strconv.ParseUint(s, 10, 64)
			return memory <= maxBytes, err
		}); err != nil {
			return err
		}
		if group == "." {
			return nil
		}
		group = filepath.Dir(group)
	}
}

func checkLimit(root *os.Root, group, name string, within func(string) (bool, error)) error {
	value, err := root.ReadFile(filepath.Join(group, name))
	// The unified root, and ancestors with no enabled controller, need
	// not expose these attributes. Any other read failure is indeterminate.
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("read ancestor %s in %q: %w", name, group, err)
	}
	ok, err := within(strings.TrimSpace(string(value)))
	if err != nil {
		return fmt.Errorf("parse ancestor %s in %q: %w", name, group, err)
	}
	if !ok {
		return fmt.Errorf("configured capacity exceeds ancestor %s in %q", name, group)
	}
	return nil
}

func cpuWithinLimit(cpuMillis uint64, value string) (bool, error) {
	fields := strings.Fields(value)
	if len(fields) != 2 {
		return false, errors.New("expected quota and period")
	}
	period, err := strconv.ParseUint(fields[1], 10, 64)
	if err != nil {
		return false, err
	}
	if period == 0 {
		return false, errors.New("CPU period cannot be zero")
	}
	if fields[0] == "max" {
		return true, nil
	}
	quota, err := strconv.ParseUint(fields[0], 10, 64)
	if err != nil {
		return false, err
	}
	// Compare cpuMillis/1000 <= quota/period without truncating
	// fractional CPUs or multiplying into a wrapping uint64.
	wantHi, wantLo := bits.Mul64(cpuMillis, period)
	limitHi, limitLo := bits.Mul64(quota, 1000)
	return wantHi < limitHi || wantHi == limitHi && wantLo <= limitLo, nil
}
