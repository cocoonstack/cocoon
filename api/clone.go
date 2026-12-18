package api

import (
	"cmp"
	"context"
	"fmt"
	"slices"
	"sync"

	"github.com/projecteru2/core/log"

	"github.com/cocoonstack/cocoon/config"
	"github.com/cocoonstack/cocoon/extend/disk"
	"github.com/cocoonstack/cocoon/extend/netresize"
	"github.com/cocoonstack/cocoon/hypervisor"
	imagebackend "github.com/cocoonstack/cocoon/images"
	"github.com/cocoonstack/cocoon/network"
	"github.com/cocoonstack/cocoon/snapshot"
	"github.com/cocoonstack/cocoon/types"
	"github.com/cocoonstack/cocoon/utils"
)

// CloneRequest keeps the snapshot's QueueSize, DiskQueueSize, Network, NICs and NoDirectIO where those are zero or nil.
type CloneRequest struct {
	// FromDir is an exported snapshot directory, used instead of the local Snapshot when set.
	FromDir  string `json:"-"`
	Snapshot string `json:"-"`
	// ID and Name are generated when empty.
	ID            string `json:"-"`
	Name          string `json:"name"`
	QueueSize     int    `json:"queue_size"`
	DiskQueueSize int    `json:"disk_queue_size"`
	Network       string `json:"network"`
	// Bridge puts the NICs on this bridge device instead of CNI.
	Bridge     string `json:"bridge"`
	NICs       *int   `json:"nics"`
	NoDirectIO *bool  `json:"no_direct_io"`
	// DataDisks come on top of the snapshot's disks.
	DataDisks   []types.DataDiskSpec `json:"data_disks"`
	RestoreMode string               `json:"restore_mode"`
	// CgroupKnobs are never inherited from the snapshot.
	types.CgroupKnobs
	// Pull fetches a base image that is missing locally.
	Pull bool `json:"pull"`
}

type cloneFn func(vmID string, vmCfg *types.VMConfig, netSetup types.NetSetup) (*types.VM, error)

type cloneSetup struct {
	vmCfg       *types.VMConfig
	vmID        string
	rollback    func()
	unlock      func()
	netProvider network.Network
	netSetup    types.NetSetup
	resizeTo    int // differs from the restored count only on an FC --pci --nics override
}

// CloneVM creates and resumes a VM from a snapshot and returns the guest steps its hot-plugged devices need; when the NIC resize after the clone fails, it returns the clone with the error.
func CloneVM(ctx context.Context, conf *config.Config, req CloneRequest) (VMWithHints, error) {
	if err := validateCloneID(req.ID); err != nil {
		return VMWithHints{}, err
	}
	if req.FromDir != "" {
		return cloneFromDir(ctx, conf, req)
	}

	snapBackend, err := initSnapshot(ctx, conf)
	if err != nil {
		return VMWithHints{}, err
	}

	snapInfo, err := snapBackend.Inspect(ctx, req.Snapshot)
	if err != nil {
		return VMWithHints{}, fmt.Errorf("inspect snapshot %s: %w", req.Snapshot, err)
	}
	hyper, err := initHypervisor(ctx, conf, snapshotBackend(conf, snapInfo.Hypervisor))
	if err != nil {
		return VMWithHints{}, err
	}

	// Pin the inspected ID: names are mutable, and a delete+reuse between Inspect and open would swap the source.
	snapID := snapInfo.ID
	if da, ok := snapBackend.(snapshot.Direct); ok {
		return cloneDirect(ctx, conf, hyper, da, snapID, req)
	}

	cfg, stream, err := snapBackend.Restore(ctx, snapID)
	if err != nil {
		return VMWithHints{}, fmt.Errorf("open snapshot %s: %w", req.Snapshot, err)
	}
	defer stream.Close() //nolint:errcheck
	defer utils.CloseOnCancel(ctx, stream)()

	return runClone(ctx, conf, hyper, cfg, fmt.Sprintf("snapshot %s", snapID), req, func(vmID string, vmCfg *types.VMConfig, netSetup types.NetSetup) (*types.VM, error) {
		return hyper.Clone(ctx, vmID, vmCfg, netSetup, &cfg, stream)
	})
}

func cloneDirect(ctx context.Context, conf *config.Config, hyper hypervisor.Hypervisor, da snapshot.Direct, snapID string, req CloneRequest) (VMWithHints, error) {
	dataDir, cfg, release, err := da.DataDir(ctx, snapID)
	if err != nil {
		return VMWithHints{}, fmt.Errorf("open snapshot %s: %w", snapID, err)
	}
	defer release()
	return cloneFromSrcDir(ctx, conf, hyper, cfg, dataDir, fmt.Sprintf("snapshot %s (direct)", snapID), req)
}

// cloneFromDir keeps the dir read-only, so concurrent clones of a golden image are safe.
func cloneFromDir(ctx context.Context, conf *config.Config, req CloneRequest) (VMWithHints, error) {
	cfg, hyper, err := openSnapshotDir(ctx, conf, req.FromDir)
	if err != nil {
		return VMWithHints{}, err
	}
	return cloneFromSrcDir(ctx, conf, hyper, cfg, req.FromDir, fmt.Sprintf("dir %s", req.FromDir), req)
}

func cloneFromSrcDir(ctx context.Context, conf *config.Config, hyper hypervisor.Hypervisor, cfg types.SnapshotConfig, srcDir, sourceLabel string, req CloneRequest) (VMWithHints, error) {
	return runClone(ctx, conf, hyper, cfg, sourceLabel, req, func(vmID string, vmCfg *types.VMConfig, netSetup types.NetSetup) (*types.VM, error) {
		return hyper.DirectClone(ctx, vmID, vmCfg, netSetup, &cfg, srcDir)
	})
}

func runClone(ctx context.Context, conf *config.Config, hyper hypervisor.Hypervisor, cfg types.SnapshotConfig, sourceLabel string, req CloneRequest, do cloneFn) (VMWithHints, error) {
	cs, err := prepareClone(ctx, conf, hyper, cfg, req)
	if err != nil {
		return VMWithHints{}, err
	}
	unlock := sync.OnceFunc(cs.unlock)
	defer unlock()

	log.WithFunc("api.runClone").Infof(ctx, "cloning VM from %s ...", sourceLabel)
	vm, cloneErr := do(cs.vmID, cs.vmCfg, cs.netSetup)
	if cloneErr != nil {
		rollbackNetwork(ctx, cs.netProvider, cs.vmID)
		cs.rollback()
		return VMWithHints{}, fmt.Errorf("clone VM: %w", cloneErr)
	}
	reseedAfterResume(ctx, conf, hyper, vm, true)
	// The deferred resize takes the ops lock itself, so the clone's reservation lock must be gone first.
	unlock()
	return finishClone(ctx, hyper, vm, cs)
}

func prepareClone(ctx context.Context, conf *config.Config, hyper hypervisor.Hypervisor, cfg types.SnapshotConfig, req CloneRequest) (cloneSetup, error) {
	vmCfg, err := cloneVMConfig(cfg, req)
	if err != nil {
		return cloneSetup{}, err
	}
	vmID := cmp.Or(req.ID, utils.GenerateID())
	vmCfg.Name = cmp.Or(vmCfg.Name, "cocoon-clone-"+network.VMIDPrefix(vmID))
	if err = vmCfg.Validate(); err != nil {
		return cloneSetup{}, err
	}
	useFC := IsFirecracker(hyper.Type())
	nics, resizeTo, err := cloneNICPlan(useFC, cfg, req.NICs)
	if err != nil {
		return cloneSetup{}, err
	}
	if len(vmCfg.DataDisks) > 0 && useFC && !cfg.PCI {
		return cloneSetup{}, fmt.Errorf("--data-disk on clone needs a --pci snapshot on Firecracker (MMIO cannot hot-plug): %w", disk.ErrUnsupportedBackend)
	}
	// Envelope pins share create's digest-lock window, which image GC's VM-then-snapshot recheck needs even for a record-backed clone.
	releasePins, err := pinEnvelopeBlobs(ctx, conf, cfg.ImageBlobIDs)
	if err != nil {
		return cloneSetup{}, err
	}
	rollbackReserve, unlock, err := prereserveVM(ctx, hyper, vmID, vmCfg, cfg.ImageBlobIDs)
	releasePins()
	if err != nil {
		return cloneSetup{}, err
	}
	fail := func(err error) (cloneSetup, error) {
		rollbackReserve()
		unlock()
		return cloneSetup{}, err
	}

	if req.Pull && vmCfg.Image != "" && vmCfg.ImageType != "" {
		ociStore, cloudimgStore, initErr := initImageBackendsForPull(ctx, conf)
		if initErr != nil {
			return fail(fmt.Errorf("init image backends: %w", initErr))
		}
		haveBlobs := true
		for hex := range cfg.ImageBlobIDs {
			haveBlobs = haveBlobs && (ociStore.OwnsBlob(hex) || cloudimgStore.OwnsBlob(hex))
		}
		ensureImage(ctx, []imagebackend.Images{ociStore, cloudimgStore}, vmCfg, haveBlobs)
	}

	netProvider, netSetup, err := initNetwork(ctx, conf, vmID, nics, vmCfg, req.Bridge, useFC)
	if err != nil {
		return fail(err)
	}

	return cloneSetup{vmCfg: vmCfg, vmID: vmID, rollback: rollbackReserve, unlock: unlock, netProvider: netProvider, netSetup: netSetup, resizeTo: resizeTo}, nil
}

func finishClone(ctx context.Context, hyper hypervisor.Hypervisor, vm *types.VM, cs cloneSetup) (VMWithHints, error) {
	out := VMWithHints{VM: vm}
	if vm.Config.PCI && len(vm.Config.DataDisks) > 0 {
		out.Hints = append(out.Hints, pciRescanHint)
	}
	if cs.resizeTo == len(vm.NetworkConfigs) {
		return out, nil
	}
	res, err := hyper.NetResize(ctx, vm.ID, netresize.Spec{Target: cs.resizeTo}, cs.netProvider)
	if err != nil {
		return out, fmt.Errorf("VM %s cloned, NIC resize to %d failed (rerun cocoon vm net): %w", vm.ID, cs.resizeTo, err)
	}
	if IsFirecracker(hyper.Type()) {
		out.Hints = slices.Compact(append(out.Hints, fcNetHints(res)...))
	}
	out.VM = refreshVM(ctx, hyper, vm)
	return out, nil
}

func validateCloneID(id string) error {
	if id != "" && !utils.ValidID(id) {
		return utils.Invalidf("--id must have the shape of a generated VM ID, got %q", id)
	}
	return nil
}

func cloneNICPlan(useFC bool, cfg types.SnapshotConfig, target *int) (restoreNICs, holdNICs int, err error) {
	if target == nil {
		return cfg.NICs, cfg.NICs, nil
	}
	if *target < 0 {
		return 0, 0, utils.Invalidf("--nics must be non-negative, got %d", *target)
	}
	if !useFC {
		return *target, *target, nil
	}
	if !cfg.PCI {
		return 0, 0, utils.WithKind(netresize.ErrUnsupportedBackend, fmt.Errorf("--nics override on clone needs a --pci snapshot on Firecracker (an MMIO snapshot restores its NIC set as is)"))
	}
	return cfg.NICs, *target, nil
}

func openSnapshotDir(ctx context.Context, conf *config.Config, dir string) (types.SnapshotConfig, hypervisor.Hypervisor, error) {
	cfg, err := readVerifiedEnvelope(dir)
	if err != nil {
		return types.SnapshotConfig{}, nil, err
	}
	hyper, err := initHypervisor(ctx, conf, snapshotBackend(conf, cfg.Hypervisor))
	return cfg, hyper, err
}

func snapshotBackend(conf *config.Config, recorded string) config.HypervisorType {
	return cmp.Or(config.HypervisorType(recorded), conf.Hypervisor())
}

func readVerifiedEnvelope(dir string) (types.SnapshotConfig, error) {
	envelope, err := snapshot.ReadSnapshotEnvelope(dir)
	if err != nil {
		return types.SnapshotConfig{}, fmt.Errorf("load envelope: %w", err)
	}
	return envelope.Config, snapshot.VerifyCOWSize(dir, envelope.Config)
}
