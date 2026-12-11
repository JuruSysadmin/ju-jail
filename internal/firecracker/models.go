package firecracker

// CPUTemplate is a Swagger CpuTemplate value. Firecracker marks the field
// deprecated, but it remains part of the v1.17.0 contract.
type CPUTemplate string

const (
	// CPUTemplateC3 selects the C3 template.
	CPUTemplateC3 CPUTemplate = "C3"
	// CPUTemplateT2 selects the T2 template.
	CPUTemplateT2 CPUTemplate = "T2"
	// CPUTemplateT2S selects the T2S template.
	CPUTemplateT2S CPUTemplate = "T2S"
	// CPUTemplateT2CL selects the T2CL template.
	CPUTemplateT2CL CPUTemplate = "T2CL"
	// CPUTemplateT2A selects the T2A template.
	CPUTemplateT2A CPUTemplate = "T2A"
)

// HugePages is a Swagger huge_pages value.
type HugePages string

const (
	// HugePagesNone uses regular 4K pages.
	HugePagesNone HugePages = "None"
	// HugePagesTransparent uses transparent hugepages via madvise.
	HugePagesTransparent HugePages = "Transparent"
	// HugePages2M uses explicit 2MiB hugetlbfs pages.
	HugePages2M HugePages = "2M"
)

// CacheType is a Swagger drive cache_type value.
type CacheType string

const (
	// CacheTypeUnsafe selects the Unsafe caching strategy.
	CacheTypeUnsafe CacheType = "Unsafe"
	// CacheTypeWriteback selects the Writeback caching strategy.
	CacheTypeWriteback CacheType = "Writeback"
)

// IOEngine is a Swagger drive io_engine value.
type IOEngine string

const (
	// IOEngineSync selects the synchronous IO engine.
	IOEngineSync IOEngine = "Sync"
	// IOEngineAsync selects the asynchronous IO engine.
	IOEngineAsync IOEngine = "Async"
)

// InstanceActionType is a Swagger action_type value.
type InstanceActionType string

const (
	instanceActionStart          InstanceActionType = "InstanceStart"
	instanceActionSendCtrlAltDel InstanceActionType = "SendCtrlAltDel"
)

// VMState is a Swagger Vm state value used by PauseInstance and ResumeInstance.
type VMState string

const (
	vmStatePaused  VMState = "Paused"
	vmStateResumed VMState = "Resumed"
)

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
	VCPUCount       uint8        `json:"vcpu_count"`
	MemSizeMiB      uint64       `json:"mem_size_mib"`
	CPUTemplate     *CPUTemplate `json:"cpu_template,omitempty"`
	SMT             *bool        `json:"smt,omitempty"`
	TrackDirtyPages *bool        `json:"track_dirty_pages,omitempty"`
	HugePages       *HugePages   `json:"huge_pages,omitempty"`
}

// VsockConfig uses the VMM's filesystem view for the private Unix endpoint.
type VsockConfig struct {
	GuestCID uint32 `json:"guest_cid"`
	UDSPath  string `json:"uds_path"`
}

// NetworkInterface connects a guest NIC to a TAP in the VMM's network namespace.
type NetworkInterface struct {
	ID       string `json:"iface_id"`
	HostDev  string `json:"host_dev_name"`
	GuestMAC string `json:"guest_mac"`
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
	CacheType    *CacheType     `json:"cache_type,omitempty"`
	IsReadOnly   *bool          `json:"is_read_only,omitempty"`
	Discard      *bool          `json:"discard,omitempty"`
	PathOnHost   *string        `json:"path_on_host,omitempty"`
	RateLimiter  *RateLimiter   `json:"rate_limiter,omitempty"`
	IOEngine     *IOEngine      `json:"io_engine,omitempty"`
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
	ActionType InstanceActionType `json:"action_type"`
}

type vmState struct {
	State VMState `json:"state"`
}
