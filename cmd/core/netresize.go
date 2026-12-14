package core

import (
	"context"
	"fmt"

	"github.com/cocoonstack/cocoon/config"
	"github.com/cocoonstack/cocoon/extend/netresize"
	"github.com/cocoonstack/cocoon/network"
	"github.com/cocoonstack/cocoon/types"
)

// NetResizeVM sets a VM's NIC count and returns the change and the guest steps it needs.
func NetResizeVM(ctx context.Context, conf *config.Config, ref string, target int) (netresize.Result, []string, error) {
	hyper, vm, err := FindVM(ctx, conf, ref)
	if err != nil {
		return netresize.Result{}, nil, fmt.Errorf("vm net: %w", err)
	}
	plumbing, err := plumbingForVM(conf, vm)
	if err != nil {
		return netresize.Result{}, nil, fmt.Errorf("vm net: %w", err)
	}
	res, err := hyper.NetResize(ctx, vm.ID, netresize.Spec{Target: target}, plumbing)
	if err != nil {
		return netresize.Result{}, nil, err
	}
	if IsFirecracker(hyper.Type()) {
		return res, fcNetHints(res), nil
	}
	return res, nil, nil
}

// plumbingForVM works at 0 NICs because NetBackend persists.
func plumbingForVM(conf *config.Config, vm *types.VM) (network.Network, error) {
	backend := vm.ResolvedNetBackend()
	if backend == "" {
		return nil, fmt.Errorf("no network backend on VM; cannot resize")
	}
	if backend == types.BackendCNI && vm.ResolvedNetnsPath() == "" {
		return nil, fmt.Errorf("cni backend but no netns; resize would target host netns")
	}
	return networkSeam(conf).ForVM(vm)
}
