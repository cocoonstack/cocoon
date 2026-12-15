package api

import (
	"context"
	"fmt"

	"github.com/cocoonstack/cocoon/config"
	"github.com/cocoonstack/cocoon/extend/netresize"
	"github.com/cocoonstack/cocoon/types"
	"github.com/cocoonstack/cocoon/utils"
)

type NetResult struct {
	netresize.Result
	Hints []string `json:"hints,omitempty"`
}

// NetResizeVM sets a VM's NIC count and returns the change and the guest steps it needs.
func NetResizeVM(ctx context.Context, conf *config.Config, ref string, target int) (NetResult, error) {
	hyper, vm, err := findVM(ctx, conf, ref)
	if err != nil {
		return NetResult{}, fmt.Errorf("vm net: %w", err)
	}
	// NetBackend persists, so the plumbing resolves at 0 NICs.
	switch backend := vm.ResolvedNetBackend(); {
	case backend == "":
		return NetResult{}, utils.Invalidf("vm net: no network backend on VM; cannot resize")
	case backend == types.BackendCNI && vm.ResolvedNetnsPath() == "":
		return NetResult{}, fmt.Errorf("vm net: cni backend but no netns; resize would target host netns")
	}
	plumbing, err := networkSeam(conf).ForVM(vm)
	if err != nil {
		return NetResult{}, fmt.Errorf("vm net: %w", err)
	}
	res, err := hyper.NetResize(ctx, vm.ID, netresize.Spec{Target: target}, plumbing)
	if err != nil {
		return NetResult{}, err
	}
	if IsFirecracker(hyper.Type()) {
		return NetResult{Result: res, Hints: fcNetHints(res)}, nil
	}
	return NetResult{Result: res}, nil
}
