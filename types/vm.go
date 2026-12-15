// Package types defines the VM, image, snapshot, network, and storage records that cocoon packages share.
package types

import (
	"cmp"
	"regexp"
	"time"

	"github.com/cocoonstack/cocoon/utils"
)

const (
	VMStateCreating VMState = "creating" // DB placeholder written, dirs/disks being prepared
	VMStateCreated  VMState = "created"  // registered, VMM process not yet started
	VMStateRunning  VMState = "running"
	VMStateStopped  VMState = "stopped"
	VMStateError    VMState = "error"

	TransitionCreate         TransitionReason = "create"
	TransitionBoot           TransitionReason = "boot"
	TransitionRestart        TransitionReason = "restart"
	TransitionClone          TransitionReason = "clone"
	TransitionRestore        TransitionReason = "restore"
	TransitionStopUser       TransitionReason = "stop-user"
	TransitionError          TransitionReason = "error"
	TransitionUnexpectedExit TransitionReason = "unexpected-exit" // any exit outside a cocoon stop; an adopted process cannot report its cause

	maxQueueSize = 32768
)

var (
	validName         = regexp.MustCompile(`^[a-zA-Z0-9][a-zA-Z0-9._-]{0,62}$`)
	validSnapshotName = regexp.MustCompile(`^[a-zA-Z0-9][a-zA-Z0-9._:/-]{0,62}$`)
	validUsername     = regexp.MustCompile(`^[a-z_][a-z0-9_-]{0,31}$`)
	// shellUnsafe rejects chars that break the cidata chpasswd scalar and the sh -c runcmd lines.
	shellUnsafe = regexp.MustCompile("[`$;|&(){}\\\\<>!'\"\\x00-\\x1f\\x7f]")
)

// VMState represents the lifecycle state of a VM.
type VMState string

// TransitionReason annotates why a VM last changed state.
type TransitionReason string

// VMConfig describes the resources requested for a new VM.
type VMConfig struct {
	Config
	Name string `json:"name"`

	RestoreMode string         `json:"-"` // memory restore mode (CH only)
	User        string         `json:"-"`
	Password    string         `json:"-"`
	DataDisks   []DataDiskSpec `json:"-"` // consumed by Create
}

// Validate checks that VMConfig fields are within acceptable ranges.
func (cfg *VMConfig) Validate() error {
	if cfg.Name == "" {
		return utils.Invalidf("vm name cannot be empty")
	}
	if !validName.MatchString(cfg.Name) {
		return utils.Invalidf("vm name %q is invalid: must match %s (max 63 chars)", cfg.Name, validName.String())
	}
	if err := cfg.ValidateSize(); err != nil {
		return err
	}
	if err := validateQueueSize("--queue-size", cfg.QueueSize); err != nil {
		return err
	}
	if err := validateQueueSize("--disk-queue-size", cfg.DiskQueueSize); err != nil {
		return err
	}
	if cfg.Mergeable && (cfg.HugePages || cfg.SharedMemory) {
		return utils.Invalidf("--mergeable needs plain private memory; drop --hugepages/--shared-memory")
	}
	if cfg.User != "" && !validUsername.MatchString(cfg.User) {
		return utils.Invalidf("--user %q is invalid: must be a lowercase Linux username (letters, digits, underscores, hyphens)", cfg.User)
	}
	if cfg.Password != "" && shellUnsafe.MatchString(cfg.Password) {
		return utils.Invalidf("--password contains unsafe shell or YAML characters")
	}
	return nil
}

// ValidateSize checks the vCPU, memory and COW disk floors.
func (cfg *VMConfig) ValidateSize() error {
	if cfg.CPU <= 0 {
		return utils.Invalidf("--cpu must be at least 1, got %d", cfg.CPU)
	}
	if cfg.Memory < 512<<20 {
		return utils.Invalidf("--memory must be at least 512M, got %d", cfg.Memory)
	}
	if cfg.Storage < 10<<30 {
		return utils.Invalidf("--storage must be at least 10G, got %d", cfg.Storage)
	}
	return nil
}

// NetSetup is the VM's host networking state, embedded in VM and reused as the initNetwork → hypervisor handoff.
type NetSetup struct {
	NetBackend     string           `json:"net_backend,omitempty"`
	NetnsPath      string           `json:"netns_path,omitempty"`
	NetBridgeDev   string           `json:"net_bridge_dev,omitempty"`
	NetworkConfigs []*NetworkConfig `json:"network_configs,omitempty"`
}

// VM is the runtime record for a VM, persisted by the hypervisor backend.
type VM struct {
	ID         string   `json:"id"`
	Hypervisor string   `json:"hypervisor,omitempty"`
	State      VMState  `json:"state"`
	Config     VMConfig `json:"config"`

	// Runtime — ToVM fills these only while State == VMStateRunning.
	PID         int    `json:"pid"`
	SocketPath  string `json:"socket_path,omitempty"`  // VMM API Unix socket
	VsockSocket string `json:"vsock_socket,omitempty"` // hybrid vsock UDS for cocoon-agent
	ConsolePath string `json:"console_path,omitempty"` // guest console: console.sock UDS or CH-allocated PTY (direct boot)

	// Placement is held from launch until the VM is Stopped; --cpuset-cpus auto records its cache domain as CPUSet.
	CPUSet    string `json:"cpuset,omitempty"`
	QueueCPUs string `json:"queue_cpus,omitempty"` // host cpus the writable virtio-blk queue threads pin to

	NetSetup

	StorageConfigs []*StorageConfig `json:"storage_configs,omitempty"`

	// FirstBooted is set after the first start; skips cidata attachment on later starts (cloudimg only).
	FirstBooted bool `json:"first_booted"`

	SnapshotIDs map[string]struct{} `json:"snapshot_ids,omitempty"`

	// TransitionGeneration increments once per committed transition, letting a consumer spot transitions it missed.
	TransitionGeneration uint64           `json:"transition_generation,omitzero"`
	LastTransitionReason TransitionReason `json:"last_transition_reason,omitempty"`
	LastTransitionAt     *time.Time       `json:"last_transition_at,omitzero"`

	CreatedAt time.Time  `json:"created_at"`
	UpdatedAt time.Time  `json:"updated_at"`
	StartedAt *time.Time `json:"started_at,omitzero"`
	StoppedAt *time.Time `json:"stopped_at,omitzero"`
}

func (v *VM) ResolvedNetnsPath() string { return cmp.Or(v.NetnsPath, v.firstNIC().NetnsPath) }

func (v *VM) ResolvedNetBackend() string {
	if len(v.NetworkConfigs) == 0 || v.NetworkConfigs[0] == nil {
		return v.NetBackend
	}
	return cmp.Or(v.NetBackend, v.NetworkConfigs[0].Backend, BackendCNI)
}

func (v *VM) ResolvedNetBridgeDev() string { return cmp.Or(v.NetBridgeDev, v.firstNIC().BridgeDev) }

func (v *VM) firstNIC() NetworkConfig {
	if len(v.NetworkConfigs) == 0 || v.NetworkConfigs[0] == nil {
		return NetworkConfig{}
	}
	return *v.NetworkConfigs[0]
}

func validateQueueSize(flag string, size int) error {
	switch {
	case size < 0:
		return utils.Invalidf("%s must be non-negative, got %d", flag, size)
	case size == 0:
		return nil
	case size > maxQueueSize || size&(size-1) != 0:
		return utils.Invalidf("%s must be a power of 2 no greater than %d, got %d", flag, maxQueueSize, size)
	}
	return nil
}
