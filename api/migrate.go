package api

import (
	"context"
	"fmt"

	"github.com/cocoonstack/cocoon/config"
	"github.com/cocoonstack/cocoon/hypervisor"
	"github.com/cocoonstack/cocoon/types"
	"github.com/cocoonstack/cocoon/utils"
)

// ReceiveVM creates a VM from a transferred migration series and leaves its guest paused.
func ReceiveVM(ctx context.Context, conf *config.Config, req CloneRequest) (*types.VM, error) {
	if req.ID != "" && !utils.ValidID(req.ID) {
		return nil, utils.Invalidf("--id must have the shape of a generated VM ID, got %q", req.ID)
	}
	cfg, hyper, err := openSnapshotDir(ctx, conf, req.FromDir)
	if err != nil {
		return nil, err
	}
	m, ok := hyper.(hypervisor.Migrator)
	if !ok {
		return nil, fmt.Errorf("migrate receive: backend %s: %w", hyper.Type(), hypervisor.ErrMigrateUnsupported)
	}
	if err = hypervisor.RequireFinalSeries(req.FromDir); err != nil {
		return nil, fmt.Errorf("migrate receive: %w", err)
	}
	// A receive killed mid-flight leaves its placeholder and maybe a VMM under this ID.
	if req.ID != "" {
		outcome, reclaimErr := hyper.ReconcileStaleCreate(ctx, req.ID)
		if reclaimErr != nil {
			return nil, fmt.Errorf("reclaim interrupted receive: %w", reclaimErr)
		}
		switch outcome {
		case hypervisor.StaleCreateBusy:
			return nil, utils.WithKind(hypervisor.ErrStateConflict, fmt.Errorf("vm %s is busy: another operation owns it", req.ID))
		case hypervisor.StaleCreateNotCreating:
			return nil, utils.WithKind(hypervisor.ErrExists, fmt.Errorf("vm %s already exists", req.ID))
		}
	}
	cs, err := prepareClone(ctx, conf, hyper, cfg, req)
	if err != nil {
		return nil, err
	}
	defer cs.unlock()
	vm, err := m.MigrateReceive(ctx, cs.vmID, cs.vmCfg, cs.netSetup, &cfg, req.FromDir)
	if err != nil {
		rollbackNetwork(ctx, cs.netProvider, cs.vmID)
		cs.rollback()
		return nil, fmt.Errorf("migrate receive: %w", err)
	}
	return vm, nil
}

func MigrateCapture(ctx context.Context, conf *config.Config, ref string, req hypervisor.MigrateRequest) (*hypervisor.MigrateRound, error) {
	_, m, err := resolveAttacher[hypervisor.Migrator](ctx, conf, ref, "migrate capture", hypervisor.ErrMigrateUnsupported)
	if err != nil {
		return nil, err
	}
	return m.MigrateCapture(ctx, ref, req)
}

func MigrateAbort(ctx context.Context, conf *config.Config, ref, series string) error {
	_, m, err := resolveAttacher[hypervisor.Migrator](ctx, conf, ref, "migrate abort", hypervisor.ErrMigrateUnsupported)
	if err != nil {
		return err
	}
	return m.MigrateAbort(ctx, ref, series)
}
