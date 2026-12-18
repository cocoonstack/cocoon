package api

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"time"

	"github.com/projecteru2/core/log"

	"github.com/cocoonstack/cocoon/config"
	"github.com/cocoonstack/cocoon/hypervisor"
	"github.com/cocoonstack/cocoon/meta"
	"github.com/cocoonstack/cocoon/network"
	bridgenet "github.com/cocoonstack/cocoon/network/bridge"
	"github.com/cocoonstack/cocoon/types"
	"github.com/cocoonstack/cocoon/utils"
)

const rollbackTimeout = 30 * time.Second

var (
	netOnce sync.Once
	netSeam *netProviders
)

var _ hypervisor.VMNetwork = (*netProviders)(nil)

// netProviders resolves and caches the network provider each VM's record names.
type netProviders struct {
	conf *config.Config

	mu     sync.Mutex
	cni    network.Network
	bridge map[string]network.Network
}

// networkSeam returns the process-wide seam, so both backends share one provider cache.
func networkSeam(conf *config.Config) *netProviders {
	netOnce.Do(func() { netSeam = &netProviders{conf: conf, bridge: map[string]network.Network{}} })
	return netSeam
}

// ForVM picks the provider from the VM's persisted network state.
func (n *netProviders) ForVM(vm *types.VM) (network.Network, error) {
	n.mu.Lock()
	defer n.mu.Unlock()
	if vm.ResolvedNetBackend() != types.BackendBridge {
		return n.cniLocked()
	}
	dev := vm.ResolvedNetBridgeDev()
	if dev == "" {
		return nil, fmt.Errorf("bridge backend but no bridge device persisted")
	}
	if cached, ok := n.bridge[dev]; ok {
		return cached, nil
	}
	p, err := initBridge(n.conf, dev)
	if err != nil {
		return nil, err
	}
	n.bridge[dev] = p
	return p, nil
}

// Recover fails the launch on error: half-built networking strands the guest.
func (n *netProviders) Recover(ctx context.Context, vm *types.VM) error {
	backend := vm.ResolvedNetBackend()
	if backend == "" || (backend == types.BackendBridge && len(vm.NetworkConfigs) == 0) {
		return nil
	}
	p, err := n.ForVM(vm)
	if err != nil {
		return err
	}
	verifyErr := p.Verify(ctx, vm.ID, vm.NetworkConfigs)
	if verifyErr == nil {
		return p.Unquiesce(ctx, vm.ID)
	}
	log.WithFunc("api.Recover").Warnf(ctx, "network incomplete for VM %s, recovering: %v", vm.ID, verifyErr)
	if _, prepErr := p.Prepare(ctx, vm.ID, &vm.Config); prepErr != nil {
		return fmt.Errorf("prepare netns: %w", prepErr)
	}
	if len(vm.NetworkConfigs) == 0 {
		return nil
	}
	_, err = p.Add(ctx, vm.ID, &vm.Config, network.AddRecover(vm.NetworkConfigs)...)
	if errors.Is(err, meta.ErrConflict) {
		_, err = p.Add(ctx, vm.ID, &vm.Config, network.AddRecover(vm.NetworkConfigs)...)
	}
	return err
}

func (n *netProviders) Quiesce(ctx context.Context, vm *types.VM) error {
	p, err := n.ForVM(vm)
	if err != nil {
		return err
	}
	return p.Quiesce(ctx, vm.ID)
}

// Cleanup leaves the tombstone on a partial CNI failure for retry or GC to resume.
func (n *netProviders) Cleanup(ctx context.Context, vmID string) error {
	bridgenet.CleanupTAPs(n.conf.BridgeTAPPrefix(), []string{vmID})
	p, err := n.cniOnly()
	if err != nil {
		return err
	}
	return p.Delete(ctx, vmID)
}

func (n *netProviders) cniOnly() (network.Network, error) {
	n.mu.Lock()
	defer n.mu.Unlock()
	return n.cniLocked()
}

func (n *netProviders) cniLocked() (network.Network, error) {
	if n.cni == nil {
		p, err := initCNI(n.conf)
		if err != nil {
			return nil, err
		}
		n.cni = p
	}
	return n.cni, nil
}

func validateNetworkChoice(netName, bridge string) error {
	if netName != "" && bridge != "" {
		return utils.Invalidf("--network and --bridge are mutually exclusive")
	}
	return nil
}

func initNetwork(ctx context.Context, conf *config.Config, vmID string, nics int, vmCfg *types.VMConfig, bridgeDev string, useFC bool) (network.Network, types.NetSetup, error) {
	var netProvider network.Network
	var err error
	if bridgeDev != "" {
		if netProvider, err = initBridge(conf, bridgeDev); err != nil {
			err = utils.WithKind(utils.ErrInvalid, err)
		}
	} else {
		netProvider, err = initCNI(conf)
	}
	if err != nil {
		return nil, types.NetSetup{}, fmt.Errorf("init network: %w", err)
	}
	nsPath, err := netProvider.Prepare(ctx, vmID, vmCfg)
	if err != nil {
		rollbackNetwork(ctx, netProvider, vmID)
		return nil, types.NetSetup{}, fmt.Errorf("prepare network: %w", err)
	}
	backend := netProvider.Type()
	// CNI no-conflist + 0 NICs runs in host netns; empty backend so resize won't mispick CNI.
	if nics <= 0 && backend == types.BackendCNI && nsPath == "" {
		return netProvider, types.NetSetup{}, nil
	}
	setup := types.NetSetup{NetBackend: backend, NetnsPath: nsPath, NetBridgeDev: bridgeDev}
	if nics <= 0 {
		return netProvider, setup, nil
	}
	queues := network.NetNumQueues(vmCfg.CPU)
	if useFC {
		queues = network.NetNumQueues(1)
	}
	specs := network.AddRange(0, nics)
	for i := range specs {
		specs[i].Queues = queues
	}
	configs, err := netProvider.Add(ctx, vmID, vmCfg, specs...)
	if err != nil {
		rollbackNetwork(ctx, netProvider, vmID)
		return nil, types.NetSetup{}, fmt.Errorf("configure network: %w", err)
	}
	setup.NetworkConfigs = configs
	return netProvider, setup, nil
}

func rollbackNetwork(ctx context.Context, netProvider network.Network, vmID string) {
	// Survive Ctrl-C, bounded so a hung plugin can't wedge the CLI.
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), rollbackTimeout)
	defer cancel()
	if delErr := netProvider.Delete(ctx, vmID); delErr != nil {
		log.WithFunc("api.rollbackNetwork").Warnf(ctx, "rollback network for %s: %v", vmID, delErr)
	}
}
