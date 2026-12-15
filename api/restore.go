package api

import (
	"context"
	"fmt"

	"github.com/projecteru2/core/log"

	"github.com/cocoonstack/cocoon/config"
	"github.com/cocoonstack/cocoon/hypervisor"
	"github.com/cocoonstack/cocoon/snapshot"
	"github.com/cocoonstack/cocoon/types"
	"github.com/cocoonstack/cocoon/utils"
)

type RestoreRequest struct {
	VM string `json:"-"`
	// FromDir is an exported snapshot directory, used instead of the local Snapshot when set.
	FromDir  string `json:"-"`
	Snapshot string `json:"snapshot"`
	// Force accepts a FromDir snapshot that does not belong to VM.
	Force       bool   `json:"-"`
	RestoreMode string `json:"restore_mode"`
}

type restoreFn func() (*types.VM, error)

func RestoreVM(ctx context.Context, conf *config.Config, req RestoreRequest) (*types.VM, error) {
	if req.FromDir != "" {
		return restoreFromDir(ctx, conf, req)
	}

	hyper, vm, err := findVM(ctx, conf, req.VM)
	if err != nil {
		return nil, fmt.Errorf("find VM %s: %w", req.VM, err)
	}
	snapBackend, err := initSnapshot(ctx, conf)
	if err != nil {
		return nil, err
	}
	snapInfo, err := snapBackend.Inspect(ctx, req.Snapshot)
	if err != nil {
		return nil, fmt.Errorf("inspect snapshot: %w", err)
	}
	if _, ok := vm.SnapshotIDs[snapInfo.ID]; !ok {
		return nil, utils.Invalidf("snapshot %s does not belong to VM %s", req.Snapshot, req.VM)
	}

	vmCfg, err := restoreVMConfig(vm, snapInfo.SnapshotConfig, req.RestoreMode)
	if err != nil {
		return nil, err
	}

	// Pin the inspected IDs: re-resolving mutable names here would let a delete+reuse bypass the ownership check above.
	if da, ok := snapBackend.(snapshot.Direct); ok {
		return restoreDirect(ctx, conf, hyper, da, snapInfo.ID, vm.ID, vmCfg)
	}

	_, stream, err := snapBackend.Restore(ctx, snapInfo.ID)
	if err != nil {
		return nil, fmt.Errorf("open snapshot: %w", err)
	}
	defer stream.Close() //nolint:errcheck
	defer utils.CloseOnCancel(ctx, stream)()

	return runRestore(ctx, conf, hyper, req.VM, fmt.Sprintf("snapshot %s", req.Snapshot), func() (*types.VM, error) {
		return hyper.Restore(ctx, vm.ID, vmCfg, stream, snapInfo.ID)
	})
}

func restoreFromDir(ctx context.Context, conf *config.Config, req RestoreRequest) (*types.VM, error) {
	cfg, err := readVerifiedEnvelope(req.FromDir)
	if err != nil {
		return nil, err
	}
	hyper, vm, err := findVM(ctx, conf, req.VM)
	if err != nil {
		return nil, fmt.Errorf("find VM %s: %w", req.VM, err)
	}
	if _, owned := vm.SnapshotIDs[cfg.ID]; !owned {
		if !req.Force {
			return nil, utils.Invalidf("snapshot envelope id %s does not belong to VM %s; pass --force to override", cfg.ID, req.VM)
		}
		log.WithFunc("api.restoreFromDir").Warnf(ctx, "snapshot envelope id %s does not belong to VM %s; --force in effect", cfg.ID, req.VM)
	}
	vmCfg, err := restoreVMConfig(vm, cfg, req.RestoreMode)
	if err != nil {
		return nil, err
	}
	releasePins, err := pinEnvelopeBlobs(ctx, conf, cfg.ImageBlobIDs)
	if err != nil {
		return nil, err
	}
	defer releasePins()
	return runRestore(ctx, conf, hyper, vm.ID, fmt.Sprintf("dir %s (direct)", req.FromDir), func() (*types.VM, error) {
		return hyper.DirectRestore(ctx, vm.ID, vmCfg, req.FromDir, cfg.ID)
	})
}

func restoreDirect(ctx context.Context, conf *config.Config, hyper hypervisor.Hypervisor, da snapshot.Direct, snapID, vmID string, vmCfg *types.VMConfig) (*types.VM, error) {
	dataDir, snapCfg, release, err := da.DataDir(ctx, snapID)
	if err != nil {
		return nil, fmt.Errorf("open snapshot: %w", err)
	}
	defer release()
	return runRestore(ctx, conf, hyper, vmID, fmt.Sprintf("snapshot %s (direct)", snapID), func() (*types.VM, error) {
		return hyper.DirectRestore(ctx, vmID, vmCfg, dataDir, snapCfg.ID)
	})
}

func runRestore(ctx context.Context, conf *config.Config, hyper hypervisor.Hypervisor, vmRef, sourceLabel string, do restoreFn) (*types.VM, error) {
	log.WithFunc("api.runRestore").Infof(ctx, "restoring VM %s from %s ...", vmRef, sourceLabel)
	result, err := do()
	if err != nil {
		return nil, fmt.Errorf("restore: %w", err)
	}
	reseedAfterResume(ctx, conf, hyper, result, false)
	return result, nil
}
