package api

import (
	"context"
	"errors"
	"fmt"
	"slices"

	"github.com/projecteru2/core/log"

	"github.com/cocoonstack/cocoon/config"
	"github.com/cocoonstack/cocoon/extend/balloon"
	"github.com/cocoonstack/cocoon/extend/disk"
	"github.com/cocoonstack/cocoon/extend/fs"
	"github.com/cocoonstack/cocoon/extend/vfio"
	"github.com/cocoonstack/cocoon/hypervisor"
	"github.com/cocoonstack/cocoon/meta"
	"github.com/cocoonstack/cocoon/types"
)

type attachedDevices struct {
	Fs      []fs.Attached   `json:"fs,omitempty"`
	Devices []vfio.Attached `json:"devices,omitempty"`
	Disks   []disk.Attached `json:"disks,omitempty"`
}

// VMView is the JSON shape of one VM; Stale marks a record still reading running whose VMM is gone.
type VMView struct {
	*types.VM
	Stale           bool             `json:"stale,omitzero"`
	AttachedDevices *attachedDevices `json:"attached_devices,omitzero"`
	Balloon         *balloon.Status  `json:"balloon,omitzero"`
}

// ResolveVMID returns the ID of the VM that ref names by full ID or exact name; an ID prefix names none.
func ResolveVMID(ctx context.Context, conf *config.Config, ref string) (string, error) {
	_, vm, err := findVM(ctx, conf, ref)
	if errors.Is(err, meta.ErrAmbiguous) || err == nil && vm.ID != ref && vm.Config.Name != ref {
		return "", fmt.Errorf("vm %s: %w", ref, hypervisor.ErrNotFound)
	}
	if err != nil {
		return "", err
	}
	return vm.ID, nil
}

// VMViews returns vms as vm list prints them: oldest first, a running record whose VMM is gone read as stopped and stale.
func VMViews(vms []*types.VM) []VMView {
	slices.SortFunc(vms, func(a, b *types.VM) int { return a.CreatedAt.Compare(b.CreatedAt) })
	views := make([]VMView, len(vms))
	for i, vm := range vms {
		var stale bool
		vm.State, stale = reconcileState(vm)
		views[i] = VMView{VM: vm, Stale: stale}
	}
	return views
}

// InspectVM adds the hot-attached devices and the balloon of a running VM to its record.
func InspectVM(ctx context.Context, conf *config.Config, ref string) (*VMView, error) {
	hyper, info, err := findVM(ctx, conf, ref)
	if err != nil {
		return nil, fmt.Errorf("inspect: %w", err)
	}
	var stale bool
	info.State, stale = reconcileState(info)

	out := &VMView{VM: info, Stale: stale}
	if info.State == types.VMStateRunning {
		if v, ok := hyper.(hypervisor.RunningViewer); ok {
			out.AttachedDevices, out.Balloon = collectRunningView(ctx, v, ref)
		} else {
			out.AttachedDevices = collectAttachedDevices(ctx, hyper, ref)
			out.Balloon = collectBalloon(ctx, hyper, ref)
		}
	}
	return out, nil
}

func collectBalloon(ctx context.Context, hyper hypervisor.Hypervisor, ref string) *balloon.Status {
	r, ok := hyper.(balloon.Resizer)
	if !ok {
		return nil
	}
	st, err := r.BalloonStatus(ctx, ref)
	if err != nil {
		log.WithFunc("api.collectBalloon").Warnf(ctx, "read balloon for %s: %v", ref, err)
	}
	return st
}

func collectRunningView(ctx context.Context, v hypervisor.RunningViewer, ref string) (*attachedDevices, *balloon.Status) {
	view, err := v.RunningView(ctx, ref)
	if err != nil {
		log.WithFunc("api.collectRunningView").Warnf(ctx, "read running state for %s: %v", ref, err)
	}
	if view == nil {
		return nil, nil
	}
	if len(view.Fs) == 0 && len(view.Devices) == 0 && len(view.Disks) == 0 {
		return nil, view.Balloon
	}
	return &attachedDevices{Fs: view.Fs, Devices: view.Devices, Disks: view.Disks}, view.Balloon
}

func collectAttachedDevices(ctx context.Context, hyper hypervisor.Hypervisor, ref string) *attachedDevices {
	devs, err := hyper.DiskList(ctx, ref)
	if err != nil {
		log.WithFunc("api.collectAttachedDevices").Warnf(ctx, "list hot-attached disks for %s: %v", ref, err)
	}
	if len(devs) == 0 {
		return nil
	}
	return &attachedDevices{Disks: devs}
}
