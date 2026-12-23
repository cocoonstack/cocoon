package hypervisor

import (
	"context"
	"errors"
	"fmt"
	"io/fs"

	"github.com/cocoonstack/cocoon/cgroup"
	"github.com/cocoonstack/cocoon/types"
	"github.com/cocoonstack/cocoon/utils"
)

func (b *Backend) SetCPUWeight(ctx context.Context, ref string, weight int) (*types.VM, error) {
	id, rec, unlock, err := b.lockEntry(ctx, ref)
	if err != nil {
		return nil, err
	}
	defer unlock()
	if rec.State == types.VMStateCreating {
		return nil, utils.WithKind(ErrStateConflict, fmt.Errorf("vm %s is still being created", id))
	}
	rec.Config.CPUWeight = weight
	knobs := cgroup.ResolveKnobs(&rec.Config.Config)
	if err = knobs.Validate(); err != nil {
		return nil, err
	}
	vm := b.ToVM(&rec)
	// The scope goes first: a record ahead of its scope hides a failed write from a caller that compares records.
	err = cgroup.SetWeight(b.Conf.CgroupParentDir(), id, knobs.Weight)
	if err != nil && (vm.PID != 0 || !errors.Is(err, fs.ErrNotExist)) {
		return nil, fmt.Errorf("set the cpu weight of vm %s: %w", id, err)
	}
	if err = b.UpdateRecord(ctx, id, func(r *VMRecord) error {
		r.Config.CPUWeight = weight
		return nil
	}); err != nil {
		return nil, fmt.Errorf("record the cpu weight of vm %s: %w", id, err)
	}
	return vm, nil
}
