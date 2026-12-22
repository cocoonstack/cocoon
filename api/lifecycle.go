package api

import (
	"context"
	"errors"
	"fmt"
	"io"

	"github.com/cocoonstack/cocoon/config"
	"github.com/cocoonstack/cocoon/hypervisor"
	"github.com/cocoonstack/cocoon/types"
	"github.com/cocoonstack/cocoon/utils"
)

type VMListFunc func(context.Context) ([]*types.VM, error)

type StaleCreateResult struct {
	ID      string                        `json:"id,omitempty"`
	Outcome hypervisor.StaleCreateOutcome `json:"outcome"`
}

type batchFn func(hypervisor.Hypervisor, context.Context, []string) ([]string, error)

func StartVMs(ctx context.Context, conf *config.Config, refs []string) ([]string, error) {
	return runBatch(ctx, conf, refs, "start", hypervisor.Hypervisor.Start)
}

func StopVMs(ctx context.Context, conf *config.Config, refs []string, spec hypervisor.StopSpec) ([]string, error) {
	if spec.Force && spec.NoEscalate {
		return nil, utils.Invalidf("--force and --no-escalate are mutually exclusive")
	}
	return runBatch(ctx, conf, refs, "stop", func(hyper hypervisor.Hypervisor, ctx context.Context, ids []string) ([]string, error) {
		return hyper.Stop(ctx, ids, spec)
	})
}

func DeleteVMs(ctx context.Context, conf *config.Config, refs []string, force bool) ([]string, error) {
	return runBatch(ctx, conf, refs, "rm", func(hyper hypervisor.Hypervisor, ctx context.Context, ids []string) ([]string, error) {
		return hyper.Delete(ctx, ids, force)
	})
}

func RunningVM(ctx context.Context, conf *config.Config, op, ref string) (*types.VM, error) {
	_, info, err := findVM(ctx, conf, ref)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", op, err)
	}
	if state, _ := reconcileState(info); state != types.VMStateRunning {
		return nil, fmt.Errorf("%s: %w", op, hypervisor.ErrNotRunning)
	}
	return info, nil
}

func OpenConsole(ctx context.Context, conf *config.Config, ref string) (io.ReadWriteCloser, error) {
	hyper, _, err := findVM(ctx, conf, ref)
	if err != nil {
		return nil, fmt.Errorf("console: %w", err)
	}
	conn, err := hyper.Console(ctx, ref)
	if err != nil {
		return nil, fmt.Errorf("console: %w", err)
	}
	return conn, nil
}

func VMLogPath(ctx context.Context, conf *config.Config, ref string) (string, error) {
	hyper, _, err := findVM(ctx, conf, ref)
	if err != nil {
		return "", fmt.Errorf("logs: %w", err)
	}
	path, err := hyper.LogPath(ctx, ref)
	if err != nil {
		return "", fmt.Errorf("logs: %w", err)
	}
	return path, nil
}

// ReconcileStaleCreate settles a VM left in Creating; an unknown ref reports StaleCreateNotFound.
func ReconcileStaleCreate(ctx context.Context, conf *config.Config, ref string) (StaleCreateResult, error) {
	hyper, vm, err := findVM(ctx, conf, ref)
	if errors.Is(err, hypervisor.ErrNotFound) {
		return StaleCreateResult{Outcome: hypervisor.StaleCreateNotFound}, nil
	}
	if err != nil {
		return StaleCreateResult{}, err
	}
	outcome, err := hyper.ReconcileStaleCreate(ctx, vm.ID)
	if err != nil {
		return StaleCreateResult{}, fmt.Errorf("reconcile stale create: %w", err)
	}
	return StaleCreateResult{ID: vm.ID, Outcome: outcome}, nil
}

func VMLister(ctx context.Context, conf *config.Config) (VMListFunc, error) {
	hypers, err := InitAllHypervisors(ctx, conf)
	if err != nil {
		return nil, err
	}
	return func(ctx context.Context) ([]*types.VM, error) {
		var all []*types.VM
		for _, h := range hypers {
			vms, listErr := h.List(ctx)
			if listErr != nil {
				return nil, fmt.Errorf("list %s: %w", h.Type(), listErr)
			}
			all = append(all, vms...)
		}
		return all, nil
	}, nil
}

// MetaEvents returns nil when the store has no event channel; callers fall back to the ticker.
func MetaEvents(ctx context.Context, conf *config.Config) <-chan struct{} {
	store, err := MetaStore(conf)
	if err != nil {
		return nil
	}
	ch, _, err := store.Events(ctx)
	if err != nil {
		return nil
	}
	return ch
}

// reconcileState reports vm's state and whether a Running record's VMM is gone; a stale record's runtime paths are cleared.
func reconcileState(vm *types.VM) (types.VMState, bool) {
	if vm.State == types.VMStateRunning && !utils.IsProcessAlive(vm.PID) {
		vm.PID, vm.SocketPath, vm.VsockSocket, vm.ConsolePath = 0, "", "", ""
		return types.VMStateStopped, true
	}
	return vm.State, false
}

// runBatch returns nil IDs only when no backend ran.
func runBatch(ctx context.Context, conf *config.Config, refs []string, verb string, fn batchFn) ([]string, error) {
	hypers, err := InitAllHypervisors(ctx, conf)
	if err != nil {
		return nil, err
	}
	routed := map[hypervisor.Hypervisor][]string{}
	for _, ref := range refs {
		owner, vm, resolveErr := resolveVMOwner(ctx, hypers, ref)
		if resolveErr != nil {
			return nil, resolveErr
		}
		routed[owner] = append(routed[owner], vm.ID)
	}
	done := []string{}
	var errs []error
	for hyper, ids := range routed {
		ok, batchErr := fn(hyper, ctx, ids)
		done = append(done, ok...)
		errs = append(errs, batchErr)
	}
	if err = errors.Join(errs...); err != nil {
		return done, fmt.Errorf("%s: %w", verb, err)
	}
	return done, nil
}
