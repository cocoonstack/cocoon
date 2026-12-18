package api

import (
	"context"
	"fmt"

	"github.com/cocoonstack/cocoon/config"
	"github.com/cocoonstack/cocoon/hypervisor"
	"github.com/cocoonstack/cocoon/types"
	"github.com/cocoonstack/cocoon/utils"
)

func ResizeVM(ctx context.Context, conf *config.Config, ref string, spec hypervisor.ResizeSpec) (before *types.VM, after VMWithHints, err error) {
	if spec == (hypervisor.ResizeSpec{}) {
		return nil, VMWithHints{}, utils.Invalidf("vm resize: one of cpu, memory and storage is required")
	}
	hyper, before, err := findVM(ctx, conf, ref)
	if err != nil {
		return nil, VMWithHints{}, fmt.Errorf("vm resize: %w", err)
	}
	resized, err := hyper.Resize(ctx, before.ID, spec)
	if err != nil {
		return nil, VMWithHints{}, fmt.Errorf("vm resize: %w", err)
	}
	return before, VMWithHints{VM: resized, Hints: resizeHints(before, resized)}, nil
}
