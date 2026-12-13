package localapi

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"math/bits"
	"os"
	"path/filepath"
	"sync"
	"time"

	"golang.org/x/sys/unix"

	"runner/internal/sandbox"
)

const (
	minFreeDiskMiBDefault = 2048
	provisionDiskOverhead = 32 << 20
	diskCheckInterval     = time.Minute
)

type diskSample struct {
	filesystem              unix.Fsid
	available, total        uint64
	freeInodes, totalInodes uint64
}

type diskGuard struct {
	workspace string
	paths     []string
	floor     uint64
	vmmBytes  uint64
	maxCopy   uint64
	probe     func(string) (diskSample, error)

	mu           sync.Mutex
	reservations map[string]uint64
	reserved     uint64
}

func (g *diskGuard) configureCopies(binary string, templates map[string]loadedTemplate) error {
	info, err := os.Lstat(binary)
	if err != nil {
		return fmt.Errorf("inspect Firecracker copy size: %w", err)
	}
	size := info.Size()
	if !info.Mode().IsRegular() || size < 0 {
		return errors.New("invalid Firecracker executable for disk admission")
	}
	g.vmmBytes = uint64(size)
	for _, template := range templates {
		g.maxCopy = max(g.maxCopy, g.copyBytes(template))
	}
	return nil
}

func (g *diskGuard) copyBytes(template loadedTemplate) uint64 {
	return template.Profile.BootArtifactBytes() + g.vmmBytes + provisionDiskOverhead
}

func newDiskGuard(cfg SupervisorConfig) *diskGuard {
	floor := cfg.MinFreeDiskMiB
	if floor == 0 {
		floor = minFreeDiskMiBDefault
	}
	paths := []string{cfg.Workspace}
	seen := map[string]bool{cfg.Workspace: true}
	for _, template := range cfg.Templates {
		for _, artifact := range []string{template.RootFS, template.Kernel, template.Manifest} {
			path := filepath.Dir(artifact)
			if !seen[path] {
				paths = append(paths, path)
				seen[path] = true
			}
		}
	}
	return &diskGuard{workspace: cfg.Workspace, paths: paths, floor: floor << 20, probe: sampleDisk, reservations: make(map[string]uint64)}
}

func sampleDisk(path string) (diskSample, error) {
	var stat unix.Statfs_t
	if err := unix.Statfs(path, &stat); err != nil {
		return diskSample{}, err
	}
	blockSize := stat.Frsize
	if blockSize <= 0 {
		blockSize = stat.Bsize
	}
	if blockSize <= 0 {
		return diskSample{}, errors.New("invalid filesystem block size")
	}
	size := uint64(blockSize)
	availableHigh, available := bits.Mul64(stat.Bavail, size)
	totalHigh, total := bits.Mul64(stat.Blocks, size)
	if availableHigh != 0 || totalHigh != 0 || available > total {
		return diskSample{}, errors.New("invalid filesystem capacity")
	}
	return diskSample{filesystem: stat.Fsid, available: available, total: total, freeInodes: stat.Ffree, totalInodes: stat.Files}, nil
}

func (g *diskGuard) reserve(id string, bytes uint64) error {
	g.mu.Lock()
	defer g.mu.Unlock()
	sample, err := g.probe(g.workspace)
	if err != nil {
		return errors.Join(errUnavailable, fmt.Errorf("inspect workspace capacity: %w", err))
	}
	// Count outstanding copies until provisioning returns, including while
	// a filesystem sample already reflects some of their writes.
	headroom := sample.available - min(sample.available, g.floor)
	minInodes := uint64(128 + 64*(len(g.reservations)+1))
	if bytes > headroom-min(headroom, g.reserved) || (sample.totalInodes > 0 && sample.freeInodes < minInodes) {
		return &sandbox.CapacityError{Resource: "workspace disk"}
	}
	g.reservations[id] = bytes
	g.reserved += bytes
	return nil
}

func (g *diskGuard) release(id string) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.reserved -= g.reservations[id]
	delete(g.reservations, id)
}

func (g *diskGuard) monitor(ctx context.Context, logger *slog.Logger) func() {
	ctx, cancel := context.WithCancel(ctx)
	done := make(chan struct{})
	go func() {
		defer close(done)
		tick := time.NewTicker(diskCheckInterval)
		defer tick.Stop()
		previous := make(map[string]string)
		for {
			g.reportDisk(ctx, logger, previous)
			select {
			case <-tick.C:
			case <-ctx.Done():
				return
			}
		}
	}()
	return func() { cancel(); <-done }
}

func (g *diskGuard) reportDisk(ctx context.Context, logger *slog.Logger, previous map[string]string) {
	seen := make(map[diskSample]bool)
	for _, path := range g.paths {
		sample, err := g.probe(path)
		if err != nil {
			if previous[path] != "unavailable" {
				logger.WarnContext(ctx, "disk capacity probe failed", "path", path, "error", err)
				previous[path] = "unavailable"
			}
			continue
		}
		minimum := g.floor
		if path == g.workspace {
			minimum += min(g.maxCopy, ^uint64(0)-minimum)
		}
		status := diskStatus(sample, minimum)
		old := previous[path]
		previous[path] = status
		duplicate := sample.filesystem != (unix.Fsid{}) && seen[sample]
		seen[sample] = true
		if status == old || (duplicate && old != "unavailable") {
			continue
		}
		if old != "" || status != "ok" {
			logDiskStatus(ctx, logger, path, status, sample)
		}
	}
}

func logDiskStatus(ctx context.Context, logger *slog.Logger, path, status string, sample diskSample) {
	level := slog.LevelWarn
	switch status {
	case "critical":
		level = slog.LevelError
	case "ok":
		level = slog.LevelInfo
	}
	logger.Log(ctx, level, "disk capacity changed", "path", path, "status", status,
		"available_bytes", sample.available, "total_bytes", sample.total,
		"free_inodes", sample.freeInodes, "total_inodes", sample.totalInodes)
}

func diskStatus(sample diskSample, floor uint64) string {
	if sample.available <= floor || (sample.totalInodes > 0 && sample.freeInodes < 192) {
		return "critical"
	}
	if sample.available <= sample.total/10 || (sample.totalInodes > 0 && sample.freeInodes <= sample.totalInodes/20) {
		return "low"
	}
	return "ok"
}
