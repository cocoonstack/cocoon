package api

import (
	"context"
	"fmt"

	"github.com/cocoonstack/cocoon/config"
	"github.com/cocoonstack/cocoon/types"
)

func SetCPUWeight(ctx context.Context, conf *config.Config, ref string, weight int) (*types.VM, error) {
	hyper, vm, err := findVM(ctx, conf, ref)
	if err != nil {
		return nil, fmt.Errorf("vm cgroup: %w", err)
	}
	updated, err := hyper.SetCPUWeight(ctx, vm.ID, weight)
	if err != nil {
		return nil, fmt.Errorf("vm cgroup: %w", err)
	}
	updated.State, _ = reconcileState(updated)
	return updated, nil
}
