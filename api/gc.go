package api

import (
	"context"
	"errors"

	"github.com/cocoonstack/cocoon/config"
	"github.com/cocoonstack/cocoon/gc"
	"github.com/cocoonstack/cocoon/hypervisor"
	"github.com/cocoonstack/cocoon/lock/vmlock"
	"github.com/cocoonstack/cocoon/network"
	"github.com/cocoonstack/cocoon/network/bridge"
	"github.com/cocoonstack/cocoon/snapshot/localfile"
)

// RunGC runs one sweep of every collector; both hypervisor backends join so a sweep protects blobs pinned by either.
func RunGC(ctx context.Context, conf *config.Config, snapOpts ...localfile.Option) error {
	backends, err := initImageBackends(ctx, conf)
	if err != nil {
		return err
	}
	netProvider, err := initCNI(conf)
	if err != nil {
		return err
	}
	snapBackend, err := initSnapshot(ctx, conf, snapOpts...)
	if err != nil {
		return err
	}
	hypers, err := InitAllHypervisors(ctx, conf)
	if err != nil {
		return err
	}

	o := gc.New()
	for _, b := range backends {
		b.RegisterGC(o)
	}
	for _, hyper := range hypers {
		hyper.RegisterGC(o)
	}
	inUse := vmInUse(hypers)
	o.Register(hypervisor.CgroupGCModule(conf.CgroupParentDir(), inUse))
	o.Register(netProvider.GCModule(inUse))
	o.Register(bridge.GCModule(conf.BridgeTAPPrefix(), inUse))
	o.Register(vmlock.GCModule(conf.RootDir))
	snapBackend.RegisterGC(o)
	return o.Run(ctx)
}

func vmInUse(hypers []hypervisor.Hypervisor) network.VMInUse {
	return func(ctx context.Context, ref string) (bool, error) {
		for _, h := range hypers {
			_, err := h.Inspect(ctx, ref)
			if err == nil {
				return true, nil
			}
			if !errors.Is(err, hypervisor.ErrNotFound) {
				return false, err
			}
		}
		return false, nil
	}
}
