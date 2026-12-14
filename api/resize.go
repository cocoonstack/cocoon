package api

import (
	"context"
	"fmt"

	"github.com/cocoonstack/cocoon/config"
	"github.com/cocoonstack/cocoon/hypervisor"
	"github.com/cocoonstack/cocoon/types"
)

func ResizeVM(ctx context.Context, conf *config.Config, ref string, spec hypervisor.ResizeSpec) (before, after *types.VM, err error) {
	hyper, before, err := findVM(ctx, conf, ref)
	if err != nil {
		return nil, nil, fmt.Errorf("vm resize: %w", err)
	}
	after, err = hyper.Resize(ctx, before.ID, spec)
	if err != nil {
		return nil, nil, fmt.Errorf("vm resize: %w", err)
	}
	return before, after, nil
}
