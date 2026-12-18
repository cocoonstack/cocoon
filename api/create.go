package api

import (
	"cmp"
	"context"
	"fmt"
	"slices"

	"github.com/projecteru2/core/log"

	"github.com/cocoonstack/cocoon/config"
	"github.com/cocoonstack/cocoon/hypervisor"
	imagebackend "github.com/cocoonstack/cocoon/images"
	"github.com/cocoonstack/cocoon/types"
	"github.com/cocoonstack/cocoon/utils"
)

// CreateRequest carries the values of vm create, named as in the VM's config JSON; sizes are bytes.
type CreateRequest struct {
	Image         string                `json:"image"`
	Hypervisor    config.HypervisorType `json:"hypervisor"`
	Name          string                `json:"name"`
	CPU           int                   `json:"cpu"`
	Memory        int64                 `json:"memory"`
	Storage       int64                 `json:"storage"`
	NICs          int                   `json:"nics"`
	QueueSize     int                   `json:"queue_size"`
	DiskQueueSize int                   `json:"disk_queue_size"`
	types.CgroupKnobs
	Network string `json:"network"`
	// Bridge puts the NICs on this bridge device instead of CNI.
	Bridge       string               `json:"bridge"`
	User         string               `json:"user"`
	Password     string               `json:"password"`
	NoDirectIO   bool                 `json:"no_direct_io"`
	NoWatchdog   bool                 `json:"no_watchdog"`
	NoBalloon    bool                 `json:"no_balloon"`
	Windows      bool                 `json:"windows"`
	SharedMemory bool                 `json:"shared_memory"`
	HugePages    bool                 `json:"hugepages"`
	Mergeable    bool                 `json:"mergeable"`
	PCI          bool                 `json:"pci"`
	DataDisks    []types.DataDiskSpec `json:"data_disks"`
}

// DefaultCreateRequest holds the CLI's defaults; CreateVM fills in none.
func DefaultCreateRequest() CreateRequest {
	return CreateRequest{CPU: 2, Memory: 1 << 30, Storage: 10 << 30, NICs: 1, User: "root", Password: "cocoon"}
}

func (r CreateRequest) Backend(conf *config.Config) config.HypervisorType {
	return cmp.Or(r.Hypervisor, conf.Hypervisor())
}

func (r CreateRequest) VMConfig() *types.VMConfig {
	return &types.VMConfig{
		Name:          r.Name,
		CPU:           r.CPU,
		Memory:        r.Memory,
		Storage:       r.Storage,
		QueueSize:     r.QueueSize,
		DiskQueueSize: r.DiskQueueSize,
		Image:         r.Image,
		Network:       r.Network,
		NoDirectIO:    r.NoDirectIO,
		NoWatchdog:    r.NoWatchdog,
		NoBalloon:     r.NoBalloon,
		Windows:       r.Windows,
		SharedMemory:  r.SharedMemory,
		HugePages:     r.HugePages,
		Mergeable:     r.Mergeable,
		PCI:           r.PCI,
		CgroupKnobs:   r.CgroupKnobs,
		User:          r.User,
		Password:      r.Password,
		DataDisks:     r.DataDisks,
	}
}

func CreateVM(ctx context.Context, conf *config.Config, req CreateRequest) (*types.VM, error) {
	vm, _, err := createVM(ctx, conf, req)
	return vm, err
}

// RunVM creates a VM, starts it and returns its record as read after the start.
func RunVM(ctx context.Context, conf *config.Config, req CreateRequest) (*types.VM, error) {
	vm, hyper, err := createVM(ctx, conf, req)
	if err != nil {
		return nil, err
	}
	log.WithFunc("api.RunVM").Infof(ctx, "VM created: %s (name: %s)", vm.ID, vm.Config.Name)
	if _, err = hyper.Start(ctx, []string{vm.ID}); err != nil {
		return nil, fmt.Errorf("start VM %s: %w", vm.ID, err)
	}
	return refreshVM(ctx, hyper, vm), nil
}

// ResolveCreateImage completes and validates vmCfg for the typ backend and resolves its image, without reserving anything.
func ResolveCreateImage(ctx context.Context, conf *config.Config, typ config.HypervisorType, vmCfg *types.VMConfig) ([]*types.StorageConfig, *types.BootConfig, error) {
	_, storageConfigs, bootCfg, err := resolveCreateImage(ctx, conf, typ, vmCfg)
	return storageConfigs, bootCfg, err
}

func createVM(ctx context.Context, conf *config.Config, req CreateRequest) (*types.VM, hypervisor.Hypervisor, error) {
	if req.NICs < 0 {
		return nil, nil, utils.Invalidf("--nics must be non-negative, got %d", req.NICs)
	}
	if err := validateNetworkChoice(req.Network, req.Bridge); err != nil {
		return nil, nil, err
	}
	typ, vmCfg := req.Backend(conf), req.VMConfig()
	owner, storageConfigs, bootCfg, err := resolveCreateImage(ctx, conf, typ, vmCfg)
	if err != nil {
		return nil, nil, err
	}
	hyper, err := initHypervisor(ctx, conf, typ)
	if err != nil {
		return nil, nil, err
	}

	vmID := utils.GenerateID()
	blobIDs := hypervisor.ExtractBlobIDs(storageConfigs, bootCfg)
	// Digest locks span resolve → reserve commit, so image GC cannot collect a blob inside the window.
	releasePins, err := owner.PinBlobs(ctx, blobIDs)
	if err != nil {
		return nil, nil, err
	}
	rollbackReserve, unlock, err := prereserveVM(ctx, hyper, vmID, vmCfg, blobIDs)
	releasePins()
	if err != nil {
		return nil, nil, err
	}
	defer unlock()

	netProvider, netSetup, err := initNetwork(ctx, conf, vmID, req.NICs, vmCfg, req.Bridge, typ == config.HypervisorFirecracker)
	if err != nil {
		rollbackReserve()
		return nil, nil, err
	}

	info, createErr := hyper.Create(ctx, vmID, vmCfg, storageConfigs, netSetup, bootCfg)
	if createErr != nil {
		rollbackNetwork(ctx, netProvider, vmID)
		rollbackReserve()
		return nil, nil, fmt.Errorf("create VM: %w", createErr)
	}
	return info, hyper, nil
}

func resolveCreateImage(ctx context.Context, conf *config.Config, typ config.HypervisorType, vmCfg *types.VMConfig) (imagebackend.Images, []*types.StorageConfig, *types.BootConfig, error) {
	if err := completeCreateConfig(vmCfg); err != nil {
		return nil, nil, nil, err
	}
	if err := validateBackendFlags(typ, vmCfg); err != nil {
		return nil, nil, nil, err
	}
	backends, err := initImageBackends(ctx, conf)
	if err != nil {
		return nil, nil, nil, err
	}
	owner, storageConfigs, bootCfg, err := resolveImage(ctx, backends, vmCfg)
	if err != nil {
		return nil, nil, nil, err
	}
	if err = validateBootCompat(typ, vmCfg, bootCfg); err != nil {
		return nil, nil, nil, err
	}
	if err = ensureFirmwarePath(conf, bootCfg, typ); err != nil {
		return nil, nil, nil, err
	}
	return owner, storageConfigs, bootCfg, nil
}

func validateBackendFlags(typ config.HypervisorType, vmCfg *types.VMConfig) error {
	if !slices.ContainsFunc(hypervisorFactories, func(f hypervisorFactory) bool { return f.typ == typ }) {
		return utils.Invalidf("unknown hypervisor %q", typ)
	}
	if typ != config.HypervisorFirecracker {
		if vmCfg.PCI {
			return utils.Invalidf("--pci is Firecracker only: Cloud Hypervisor always uses virtio-pci")
		}
		return nil
	}
	switch {
	case vmCfg.Windows:
		return utils.Invalidf("--fc and --windows are mutually exclusive: Firecracker does not support Windows guests")
	case vmCfg.SharedMemory:
		return utils.Invalidf("--fc and --shared-memory are mutually exclusive: Firecracker does not support vhost-user-fs hot-plug")
	case vmCfg.HugePages:
		return utils.Invalidf("--fc and --hugepages are mutually exclusive: Firecracker cannot restore hugetlbfs-backed snapshots")
	case vmCfg.Mergeable:
		return utils.Invalidf("--fc and --mergeable are mutually exclusive: Firecracker has no KSM madvise knob")
	case vmCfg.NoWatchdog:
		return utils.Invalidf("--fc and --no-watchdog are mutually exclusive: Firecracker does not expose a virtio watchdog")
	}
	return nil
}

func validateBootCompat(typ config.HypervisorType, vmCfg *types.VMConfig, bootCfg *types.BootConfig) error {
	directBoot := hypervisor.IsDirectBoot(bootCfg)
	if vmCfg.Windows && directBoot {
		return utils.Invalidf("--windows requires cloudimg (UEFI boot), got OCI direct boot image")
	}
	if typ == config.HypervisorFirecracker && !directBoot {
		return utils.Invalidf("--fc requires OCI images (direct kernel boot): Firecracker does not support UEFI/cloudimg boot")
	}
	return nil
}

func prereserveVM(ctx context.Context, hyper hypervisor.Hypervisor, vmID string, vmCfg *types.VMConfig, blobIDs map[string]struct{}) (rollback, unlock func(), err error) {
	unlock, err = hyper.LockVMOps(ctx, vmID)
	if err != nil {
		return nil, nil, err
	}
	if err := hyper.PrereserveVM(ctx, vmID, vmCfg, blobIDs); err != nil {
		unlock()
		return nil, nil, fmt.Errorf("reserve VM record: %w", err)
	}
	return func() { hyper.RollbackCreate(ctx, vmID, vmCfg.Name) }, unlock, nil
}
