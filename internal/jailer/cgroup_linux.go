package jailer

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"

	"golang.org/x/sys/unix"
)

var (
	errCgroupIdentity     = errors.New("cgroup identity changed")
	errControllerDisabled = errors.New("controller is not enabled by the delegated parent")
)

type limitEntry struct {
	name, value string
}

func (l ResourceLimits) entries() []limitEntry {
	return []limitEntry{
		{"cpu.max", fmt.Sprintf("%d %d", l.CPUQuota.Microseconds(), l.CPUPeriod.Microseconds())},
		{"memory.max", strconv.FormatUint(l.MemoryBytes, 10)},
		{"memory.swap.max", strconv.FormatUint(l.SwapBytes, 10)},
		{"pids.max", strconv.FormatUint(uint64(l.TaskLimit), 10)},
	}
}

// cgroup owns the exclusive leaf and the descriptors pinning its identity.
// Its release method is called by the same serialized worker as workspace
// cleanup. Other code only reads the descriptors before returning readiness.
type cgroup struct {
	parent, leaf *os.Root
	name         string
	identity     os.FileInfo
	removed      bool
	closeErr     error
}

func reserveCgroup(ctx context.Context, p ResourcePolicy, id string) (*cgroup, error) {
	if err := validateDelegation(p.root); err != nil {
		return nil, err
	}
	parent, err := os.OpenRoot(p.root)
	if err != nil {
		return nil, fmt.Errorf("open delegated cgroup root: %w", err)
	}
	if err := checkDelegatedParent(parent); err != nil {
		return nil, errors.Join(err, parent.Close())
	}
	if err := ctx.Err(); err != nil {
		return nil, errors.Join(err, parent.Close())
	}
	g, err := newCgroup(parent, id)
	if g == nil || err != nil {
		return g, err
	}
	// Return the owner even on partial configuration failure.
	return g, g.configure(ctx, p.limits.entries())
}

func validateDelegation(path string) error {
	if err := canonicalTrustedPath(path); err != nil {
		return err
	}
	var fs unix.Statfs_t
	if err := unix.Statfs(path, &fs); err != nil {
		return fmt.Errorf("inspect delegated mount: %w", err)
	}
	if fs.Type != unix.CGROUP2_SUPER_MAGIC || fs.Flags&unix.ST_RDONLY != 0 {
		return errors.New("delegated root must be on writable cgroup v2")
	}
	member, err := os.ReadFile("/proc/self/cgroup")
	if err != nil {
		return fmt.Errorf("read supervisor cgroup: %w", err)
	}
	if err := checkSupervisorMembership(path, string(member)); err != nil {
		return err
	}
	// The jailer discovers its mount independently. Require one full unified
	// mount at the conventional path so its relative argument has one meaning.
	mounts, err := os.Open("/proc/self/mountinfo")
	if err != nil {
		return fmt.Errorf("open mountinfo: %w", err)
	}
	return errors.Join(checkUnifiedMount(mounts, path), mounts.Close())
}

func checkSupervisorMembership(path, membership string) error {
	for line := range strings.SplitSeq(membership, "\n") {
		group, ok := strings.CutPrefix(line, "0::")
		if ok && filepath.IsAbs(group) && filepath.Clean(group) == group &&
			filepath.Join(unifiedMount, filepath.Dir(group)) == path {
			return nil
		}
	}
	return errors.New("supervisor must run in a direct subgroup of the delegated root")
}

func checkDelegatedParent(parent *os.Root) error {
	fd, err := parent.Open(".")
	if err != nil {
		return fmt.Errorf("open delegated directory for validation: %w", err)
	}
	var value [8]byte
	n, attrErr := unix.Fgetxattr(int(fd.Fd()), "user.delegate", value[:])
	if err := errors.Join(attrErr, fd.Close()); err != nil {
		return fmt.Errorf("read systemd delegation marker: %w", err)
	}
	if n != 1 || value[0] != '1' {
		return errors.New("cgroup root is not marked as delegated by systemd")
	}
	return checkControllers(parent)
}

func checkUnifiedMount(r io.Reader, path string) error {
	scanner := bufio.NewScanner(r)
	matches := 0
	for scanner.Scan() {
		before, after, ok := strings.Cut(scanner.Text(), " - ")
		fields, fs := strings.Fields(before), strings.Fields(after)
		if !ok || len(fields) < 6 || len(fs) < 1 {
			return errors.New("invalid mountinfo entry")
		}
		if fs[0] == "cgroup2" {
			if fields[3] != "/" || fields[4] != unifiedMount {
				return errors.New("ambiguous cgroup v2 mount for jailer association")
			}
			matches++
		} else if fields[4] == unifiedMount ||
			(strings.HasPrefix(fields[4], unifiedMount+"/") && (path == fields[4] || strings.HasPrefix(path, fields[4]+"/"))) {
			return errors.New("nested mount shadows delegated cgroup path")
		}
	}
	if err := scanner.Err(); err != nil {
		return err
	}
	if matches != 1 {
		return errors.New("expected a single unified cgroup v2 mount at /sys/fs/cgroup")
	}
	return nil
}

func checkControllers(parent *os.Root) error {
	mode, err := parent.ReadFile("cgroup.type")
	if err != nil {
		return fmt.Errorf("read cgroup domain type: %w", err)
	}
	if strings.TrimSpace(string(mode)) != "domain" {
		return errors.New("delegated cgroup must be a domain")
	}
	enabled, err := parent.ReadFile("cgroup.subtree_control")
	if err != nil {
		return fmt.Errorf("read delegated controllers: %w", err)
	}
	for _, name := range []string{"cpu", "memory", "pids"} {
		if !slices.Contains(strings.Fields(string(enabled)), name) {
			return fmt.Errorf("%s: %w", name, errControllerDisabled)
		}
	}
	return nil
}

func newCgroup(parent *os.Root, id string) (*cgroup, error) {
	if err := parent.Mkdir(id, 0o755); err != nil {
		return nil, errors.Join(fmt.Errorf("reserve exclusive cgroup %q: %w", id, err), parent.Close())
	}
	g := &cgroup{parent: parent, name: id}
	identity, err := parent.Lstat(id)
	if err != nil {
		return g, fmt.Errorf("identify reserved cgroup: %w", err)
	}
	g.identity = identity
	leaf, err := parent.OpenRoot(id)
	if err != nil {
		return g, fmt.Errorf("open reserved cgroup: %w", err)
	}
	g.leaf = leaf
	return g, g.verifyIdentity()
}

func (g *cgroup) configure(ctx context.Context, entries []limitEntry) error {
	for _, entry := range entries {
		if err := ctx.Err(); err != nil {
			return err
		}
		// Existing kernel attributes only. Never create an ordinary file.
		f, err := g.leaf.OpenFile(entry.name, os.O_WRONLY|os.O_TRUNC, 0)
		if err != nil {
			return fmt.Errorf("open cgroup limit %s: %w", entry.name, err)
		}
		_, err = io.WriteString(f, entry.value+"\n")
		if err := errors.Join(err, f.Close()); err != nil {
			return fmt.Errorf("apply cgroup limit %s: %w", entry.name, err)
		}
	}
	return g.verifyLimits(entries)
}

func (g *cgroup) verifyIdentity() error {
	current, err := g.parent.Lstat(g.name)
	if err != nil {
		return err
	}
	if g.identity == nil || !current.IsDir() || !os.SameFile(current, g.identity) {
		return errCgroupIdentity
	}
	if g.leaf != nil {
		opened, err := g.leaf.Stat(".")
		if err != nil {
			return err
		}
		if !os.SameFile(current, opened) {
			return fmt.Errorf("descriptor no longer matches reserved leaf: %w", errCgroupIdentity)
		}
	}
	return nil
}

func (g *cgroup) verifyLimits(entries []limitEntry) error {
	for _, entry := range entries {
		actual, err := g.leaf.ReadFile(entry.name)
		if err != nil {
			return fmt.Errorf("read cgroup limit %s: %w", entry.name, err)
		}
		if strings.Join(strings.Fields(string(actual)), " ") != entry.value {
			return fmt.Errorf("cgroup limit %s differs from requested value", entry.name)
		}
	}
	return nil
}

func (g *cgroup) verifyVMM(pid int, limits ResourceLimits) error {
	if err := g.verifyIdentity(); err != nil {
		return err
	}
	members, err := g.leaf.ReadFile("cgroup.procs")
	if err != nil {
		return fmt.Errorf("read cgroup membership: %w", err)
	}
	if strings.TrimSpace(string(members)) != strconv.Itoa(pid) {
		return errors.New("supervised VMM is not the sole process in the reserved cgroup")
	}
	return g.verifyLimits(limits.entries())
}

// The cgroup was acquired after the workspace. Release it first and keep
// the workspace owned while a cgroup retry is still required.
func (g *cgroup) releaseBefore(workspaceRelease func() error) func() error {
	return func() error {
		if err := g.release(); err != nil {
			return fmt.Errorf("release cgroup: %w", err)
		}
		return workspaceRelease()
	}
}

func (g *cgroup) release() error {
	if g.removed {
		return g.closeErr
	}
	if err := g.removeEmpty(); err != nil {
		return err
	}
	g.removed = true
	g.closeErr = g.parent.Close()
	if g.leaf != nil {
		g.closeErr = errors.Join(g.closeErr, g.leaf.Close())
	}
	return g.closeErr
}

func (g *cgroup) removeEmpty() error {
	if err := g.verifyIdentity(); err != nil {
		// A renamed leaf is still owned. Its disappearance from the reserved
		// path is insufficient evidence that the kernel removed it.
		return fmt.Errorf("verify cgroup before removal: %w", err)
	}
	populated, err := g.populated()
	if err != nil {
		return err
	}
	if populated {
		return errors.New("cgroup still populated")
	}
	if err := g.verifyIdentity(); err != nil {
		return fmt.Errorf("recheck cgroup before removal: %w", err)
	}
	// rmdir atomically rejects a populated group or existing children,
	// even if events changed since the preceding read.
	return g.parent.Remove(g.name)
}

func (g *cgroup) populated() (bool, error) {
	root, name := g.parent, filepath.Join(g.name, "cgroup.events")
	if g.leaf != nil {
		root, name = g.leaf, "cgroup.events"
	}
	events, err := root.ReadFile(name)
	if err != nil {
		return false, fmt.Errorf("read cgroup events: %w", err)
	}
	for line := range strings.SplitSeq(string(events), "\n") {
		switch strings.TrimSpace(line) {
		case "populated 0":
			return false, nil
		case "populated 1":
			return true, nil
		}
	}
	return false, errors.New("cgroup population could not be verified")
}

// RecoverCgroup terminates and removes a previously owned jailer leaf. The
// caller proves ownership from durable state and holds the delegation lock.
func RecoverCgroup(ctx context.Context, delegated, id string) (failure error) {
	if !validID.MatchString(id) {
		return errors.New("invalid jailer cgroup ID")
	}
	if err := validateDelegation(delegated); err != nil {
		return err
	}
	parent, err := os.OpenRoot(delegated)
	if err != nil {
		return err
	}
	defer func() { failure = errors.Join(failure, parent.Close()) }()
	if err := checkDelegatedParent(parent); err != nil {
		return err
	}
	identity, err := parent.Lstat(id)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	if !identity.IsDir() {
		return errCgroupIdentity
	}
	leaf, err := parent.OpenRoot(id)
	if err != nil {
		return err
	}
	defer func() { failure = errors.Join(failure, leaf.Close()) }()
	return (&cgroup{parent: parent, leaf: leaf, name: id, identity: identity}).recover(ctx)
}

func (g *cgroup) recover(ctx context.Context) error {
	if err := g.verifyIdentity(); err != nil {
		return err
	}
	entries, err := fs.ReadDir(g.leaf.FS(), ".")
	if err != nil {
		return err
	}
	for _, entry := range entries {
		if entry.IsDir() {
			return errors.New("jailer cgroup has unexpected descendants")
		}
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	populated, err := g.populated()
	if err != nil {
		return err
	}
	if populated {
		if err := g.killAndWait(ctx); err != nil {
			return err
		}
	}
	return g.removeEmpty()
}

func (g *cgroup) killAndWait(ctx context.Context) error {
	f, err := g.leaf.OpenFile("cgroup.kill", os.O_WRONLY, 0)
	if err != nil {
		return fmt.Errorf("open cgroup.kill: %w", err)
	}
	_, err = io.WriteString(f, "1\n")
	if err := errors.Join(err, f.Close()); err != nil {
		return fmt.Errorf("kill cgroup: %w", err)
	}
	tick := time.NewTicker(25 * time.Millisecond)
	defer tick.Stop()
	for {
		populated, err := g.populated()
		if err != nil || !populated {
			return err
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-tick.C:
		}
	}
}
