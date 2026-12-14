package api

import (
	"context"
	"fmt"
	"time"

	"github.com/projecteru2/core/log"

	"github.com/cocoonstack/cocoon/config"
	"github.com/cocoonstack/cocoon/hypervisor"
	imagebackend "github.com/cocoonstack/cocoon/images"
	"github.com/cocoonstack/cocoon/network"
	"github.com/cocoonstack/cocoon/types"
	"github.com/cocoonstack/cocoon/utils"
)

const rollbackTimeout = 30 * time.Second

// CreateRequest carries the Config as requested; CreateVM completes its name and data disks in place.
type CreateRequest struct {
	Config     *types.VMConfig
	Hypervisor config.HypervisorType
	NICs       int
	// Bridge puts the NICs on this bridge device instead of CNI.
	Bridge string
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
		return nil, nil, fmt.Errorf("--nics must be non-negative, got %d", req.NICs)
	}
	vmCfg := req.Config
	owner, storageConfigs, bootCfg, err := resolveCreateImage(ctx, conf, req.Hypervisor, vmCfg)
	if err != nil {
		return nil, nil, err
	}
	hyper, err := initHypervisor(ctx, conf, req.Hypervisor)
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

	netProvider, netSetup, err := initNetwork(ctx, conf, vmID, req.NICs, vmCfg, req.Bridge, req.Hypervisor == config.HypervisorFirecracker)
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
	if typ != config.HypervisorFirecracker {
		if vmCfg.PCI {
			return fmt.Errorf("--pci is Firecracker only: Cloud Hypervisor always uses virtio-pci")
		}
		return nil
	}
	switch {
	case vmCfg.Windows:
		return fmt.Errorf("--fc and --windows are mutually exclusive: Firecracker does not support Windows guests")
	case vmCfg.SharedMemory:
		return fmt.Errorf("--fc and --shared-memory are mutually exclusive: Firecracker does not support vhost-user-fs hot-plug")
	case vmCfg.HugePages:
		return fmt.Errorf("--fc and --hugepages are mutually exclusive: Firecracker cannot restore hugetlbfs-backed snapshots")
	case vmCfg.Mergeable:
		return fmt.Errorf("--fc and --mergeable are mutually exclusive: Firecracker has no KSM madvise knob")
	case vmCfg.NoWatchdog:
		return fmt.Errorf("--fc and --no-watchdog are mutually exclusive: Firecracker does not expose a virtio watchdog")
	}
	return nil
}

func validateBootCompat(typ config.HypervisorType, vmCfg *types.VMConfig, bootCfg *types.BootConfig) error {
	directBoot := hypervisor.IsDirectBoot(bootCfg)
	if vmCfg.Windows && directBoot {
		return fmt.Errorf("--windows requires cloudimg (UEFI boot), got OCI direct boot image")
	}
	if typ == config.HypervisorFirecracker && !directBoot {
		return fmt.Errorf("--fc requires OCI images (direct kernel boot): Firecracker does not support UEFI/cloudimg boot")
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

func tapQueues(cpu int, useFC bool) int {
	if useFC {
		return network.NetNumQueues(1)
	}
	return network.NetNumQueues(cpu)
}

func initNetwork(ctx context.Context, conf *config.Config, vmID string, nics int, vmCfg *types.VMConfig, bridgeDev string, useFC bool) (network.Network, types.NetSetup, error) {
	var netProvider network.Network
	var err error
	if bridgeDev != "" {
		netProvider, err = initBridge(conf, bridgeDev)
	} else {
		netProvider, err = initCNI(conf)
	}
	if err != nil {
		return nil, types.NetSetup{}, fmt.Errorf("init network: %w", err)
	}
	nsPath, err := netProvider.Prepare(ctx, vmID, vmCfg)
	if err != nil {
		rollbackNetwork(ctx, netProvider, vmID)
		return nil, types.NetSetup{}, fmt.Errorf("prepare network: %w", err)
	}
	backend := netProvider.Type()
	// CNI no-conflist + 0 NICs runs in host netns; empty backend so resize won't mispick CNI.
	if nics <= 0 && backend == types.BackendCNI && nsPath == "" {
		return netProvider, types.NetSetup{}, nil
	}
	setup := types.NetSetup{NetBackend: backend, NetnsPath: nsPath, NetBridgeDev: bridgeDev}
	if nics <= 0 {
		return netProvider, setup, nil
	}
	specs := network.AddRange(0, nics)
	for i := range specs {
		specs[i].Queues = tapQueues(vmCfg.CPU, useFC)
	}
	configs, err := netProvider.Add(ctx, vmID, vmCfg, specs...)
	if err != nil {
		rollbackNetwork(ctx, netProvider, vmID)
		return nil, types.NetSetup{}, fmt.Errorf("configure network: %w", err)
	}
	setup.NetworkConfigs = configs
	return netProvider, setup, nil
}

func rollbackNetwork(ctx context.Context, netProvider network.Network, vmID string) {
	// Survive Ctrl-C, bounded so a hung plugin can't wedge the CLI.
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), rollbackTimeout)
	defer cancel()
	if delErr := netProvider.Delete(ctx, vmID); delErr != nil {
		log.WithFunc("api.rollbackNetwork").Warnf(ctx, "rollback network for %s: %v", vmID, delErr)
	}
}
