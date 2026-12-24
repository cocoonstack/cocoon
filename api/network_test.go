package api

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"strings"
	"testing"

	"github.com/cocoonstack/cocoon/config"
	"github.com/cocoonstack/cocoon/meta"
	"github.com/cocoonstack/cocoon/network"
	"github.com/cocoonstack/cocoon/types"
	"github.com/cocoonstack/cocoon/utils"
)

func TestRecoverRetriesAnAddThatFinishedAnInterruptedTeardown(t *testing.T) {
	fake := &recoverNetwork{addErrs: []error{fmt.Errorf("teardown interrupted, retry: %w", meta.ErrConflict)}}
	vm := &types.VM{ID: "vm1", NetworkConfigs: []*types.NetworkConfig{{TAP: "tap0", MAC: "02:00:00:00:00:01"}}}

	if err := recoverOn(t.Context(), fake, vm); err != nil {
		t.Fatalf("Recover = %v, want the start to converge in one attempt", err)
	}
	if fake.adds != 2 {
		t.Fatalf("Add calls = %d, want a second Add after the one that finished the teardown", fake.adds)
	}
}

func TestForVMReadsTheConflistsOfEachCall(t *testing.T) {
	conf := testConf(t)
	conf.CNIConfDir = filepath.Join(conf.RootDir, "net.d")
	vm := &types.VM{ID: "vm1"}

	before, err := networkSeam(conf).ForVM(vm)
	if err != nil {
		t.Fatalf("ForVM: %v", err)
	}
	if _, err := before.Add(t.Context(), vm.ID, &types.VMConfig{}); err == nil {
		t.Fatal("Add with no conflist = nil, want network provider not configured")
	}
	writeFile(t, filepath.Join(conf.CNIConfDir, "10-net.conflist"), `{"cniVersion":"1.0.0","name":"net","plugins":[{"type":"bridge"}]}`)

	after, err := networkSeam(conf).ForVM(vm)
	if err != nil {
		t.Fatalf("ForVM: %v", err)
	}
	if _, err := after.Add(t.Context(), vm.ID, &types.VMConfig{}); err != nil {
		t.Fatalf("Add after the conflist appeared = %v, want the provider built from the current conflists", err)
	}
}

func TestInitNetworkRefusesABridgeThatDoesNotExist(t *testing.T) {
	_, _, err := initNetwork(t.Context(), &config.Config{}, "vm1", 1, &types.VMConfig{}, "cocoon-no-such-br", false)
	if !errors.Is(err, utils.ErrInvalid) || !strings.Contains(err.Error(), "init network: init bridge network: ") {
		t.Fatalf("initNetwork = %v, want the bridge rejection", err)
	}
}

type recoverNetwork struct {
	network.Network
	addErrs []error
	adds    int
}

func (f *recoverNetwork) Verify(context.Context, string, []*types.NetworkConfig) error {
	return fmt.Errorf("teardown pending")
}

func (f *recoverNetwork) Prepare(context.Context, string, *types.VMConfig) (string, error) {
	return "", nil
}

func (f *recoverNetwork) Add(context.Context, string, *types.VMConfig, ...network.AddSpec) ([]*types.NetworkConfig, error) {
	f.adds++
	if len(f.addErrs) == 0 {
		return nil, nil
	}
	err := f.addErrs[0]
	f.addErrs = f.addErrs[1:]
	return nil, err
}
