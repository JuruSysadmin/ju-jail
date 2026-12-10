package firecracker

// InstanceState is the read-only state returned by DescribeInstance.
type InstanceState string

const (
	InstanceNotStarted InstanceState = "Not started"
	InstanceRunning    InstanceState = "Running"
	InstancePaused     InstanceState = "Paused"
)

type InstanceInfo struct {
	AppName    string
	ID         string
	State      InstanceState
	VMMVersion string
}

type VersionInfo struct {
	FirecrackerVersion string
}

// MachineConfig describes the guest. Nil pointers leave optional fields unset.
type MachineConfig struct {
	VCPUCount       uint8   `json:"vcpu_count"`
	MemSizeMiB      uint64  `json:"mem_size_mib"`
	CPUTemplate     *string `json:"cpu_template,omitempty"`
	SMT             *bool   `json:"smt,omitempty"`
	TrackDirtyPages *bool   `json:"track_dirty_pages,omitempty"`
	HugePages       *string `json:"huge_pages,omitempty"`
}

// BootSource paths are resolved by Firecracker in its own filesystem view.
type BootSource struct {
	KernelImagePath string  `json:"kernel_image_path"`
	BootArgs        *string `json:"boot_args,omitempty"`
	InitrdPath      *string `json:"initrd_path,omitempty"`
}

// Drive represents either a virtio-block or vhost-user-block drive.
// Paths and backend sockets are resolved in the VMM's filesystem view.
type Drive struct {
	ID           string         `json:"drive_id"`
	IsRootDevice bool           `json:"is_root_device"`
	PartUUID     *string        `json:"partuuid,omitempty"`
	CacheType    *string        `json:"cache_type,omitempty"`
	IsReadOnly   *bool          `json:"is_read_only,omitempty"`
	Discard      *bool          `json:"discard,omitempty"`
	PathOnHost   *string        `json:"path_on_host,omitempty"`
	RateLimiter  *RateLimiter   `json:"rate_limiter,omitempty"`
	IOEngine     *string        `json:"io_engine,omitempty"`
	BlockSize    *uint32        `json:"blk_size,omitempty"`
	Topology     *BlockTopology `json:"topology,omitempty"`
	Socket       *string        `json:"socket,omitempty"`
}

type RateLimiter struct {
	Bandwidth *TokenBucket `json:"bandwidth,omitempty"`
	Ops       *TokenBucket `json:"ops,omitempty"`
}

type TokenBucket struct {
	RefillTime   int64  `json:"refill_time"`
	Size         int64  `json:"size"`
	OneTimeBurst *int64 `json:"one_time_burst,omitempty"`
}

type BlockTopology struct {
	PhysicalBlockExp *uint8  `json:"physical_block_exp,omitempty"`
	AlignmentOffset  *uint8  `json:"alignment_offset,omitempty"`
	MinIOSize        *uint16 `json:"min_io_size,omitempty"`
	OptIOSize        *uint32 `json:"opt_io_size,omitempty"`
}

type instanceAction struct {
	ActionType string `json:"action_type"`
}

type vmState struct {
	State string `json:"state"`
}
