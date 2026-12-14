package core

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/cocoonstack/cocoon/config"
	"github.com/cocoonstack/cocoon/extend/netresize"
	"github.com/cocoonstack/cocoon/hypervisor"
	"github.com/cocoonstack/cocoon/types"
)

func TestSnapshotBackendFollowsTheRecordedType(t *testing.T) {
	tests := []struct {
		useFirecracker bool
		recorded       string
		want           config.HypervisorType
	}{
		{false, "", config.HypervisorCloudHypervisor},
		{true, "", config.HypervisorFirecracker},
		{false, string(config.HypervisorFirecracker), config.HypervisorFirecracker},
		{true, string(config.HypervisorCloudHypervisor), config.HypervisorCloudHypervisor},
	}
	for _, tt := range tests {
		conf := &config.Config{UseFirecracker: tt.useFirecracker}
		if got := snapshotBackend(conf, tt.recorded); got != tt.want {
			t.Errorf("snapshotBackend(use_firecracker=%v, %q) = %s, want %s", tt.useFirecracker, tt.recorded, got, tt.want)
		}
	}
}

func TestCloneNICPlan(t *testing.T) {
	pci := types.SnapshotConfig{PCI: true, NICs: 1}
	mmio := types.SnapshotConfig{NICs: 1}
	tests := []struct {
		name       string
		useFC      bool
		cfg        types.SnapshotConfig
		target     *int
		wantInit   int
		wantResize int
		wantErr    bool
	}{
		{name: "inherit", useFC: true, cfg: pci, wantInit: 1, wantResize: 1},
		{name: "cloud hypervisor swaps during restore", cfg: mmio, target: new(3), wantInit: 3, wantResize: 3},
		{name: "firecracker pci restores then resizes", useFC: true, cfg: pci, target: new(3), wantInit: 1, wantResize: 3},
		{name: "firecracker mmio rejected", useFC: true, cfg: mmio, target: new(3), wantErr: true},
		{name: "negative rejected", useFC: true, cfg: pci, target: new(-1), wantErr: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			initNICs, resize, err := cloneNICPlan(tt.useFC, tt.cfg, tt.target)
			if (err != nil) != tt.wantErr {
				t.Fatalf("err = %v, wantErr %v", err, tt.wantErr)
			}
			if !tt.wantErr && (initNICs != tt.wantInit || resize != tt.wantResize) {
				t.Fatalf("plan = (%d, %d), want (%d, %d)", initNICs, resize, tt.wantInit, tt.wantResize)
			}
		})
	}
}

func TestPrepareCloneRejectsTheRequestBeforeReserving(t *testing.T) {
	mmio := types.SnapshotConfig{CPU: 1, Memory: 512 << 20, Storage: 10 << 30, NICs: 1}
	tests := []struct {
		name string
		req  CloneRequest
		want string
	}{
		{name: "nics on a firecracker mmio snapshot", req: CloneRequest{NICs: new(2)}, want: "--nics override"},
		{name: "data disk on a firecracker mmio snapshot", req: CloneRequest{DataDisks: []types.DataDiskSpec{{Size: 1 << 30}}}, want: "--data-disk on clone"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			hyper := &reserveSpyHypervisor{}

			_, err := prepareClone(t.Context(), &config.Config{}, hyper, mmio, tt.req)

			if err == nil || !strings.Contains(err.Error(), tt.want) {
				t.Fatalf("err = %v, want a %q rejection", err, tt.want)
			}
			if hyper.locked {
				t.Error("prepareClone took the reservation lock before rejecting the request")
			}
		})
	}
}

func TestReceiveVMRejectsABadIDBeforeReadingTheSeries(t *testing.T) {
	_, err := ReceiveVM(t.Context(), &config.Config{}, CloneRequest{FromDir: "/no/such/series", ID: "nope"})
	if err == nil || !strings.Contains(err.Error(), `--id must have the shape of a generated VM ID, got "nope"`) {
		t.Fatalf("err = %v, want the --id rejection", err)
	}
}

func TestFinishCloneReturnsTheVMWhenTheNICResizeFails(t *testing.T) {
	vm := &types.VM{ID: "vm1", NetworkConfigs: []*types.NetworkConfig{{}}}

	got, _, err := finishClone(t.Context(), &reserveSpyHypervisor{}, vm, cloneSetup{resizeTo: 3})

	if err == nil || !strings.Contains(err.Error(), "NIC resize to 3 failed") {
		t.Fatalf("err = %v, want the failed resize", err)
	}
	if got != vm {
		t.Errorf("VM = %v, want the clone, which is running", got)
	}
}

type reserveSpyHypervisor struct {
	hypervisor.Hypervisor
	locked bool
}

func (h *reserveSpyHypervisor) Type() string { return string(config.HypervisorFirecracker) }

func (h *reserveSpyHypervisor) LockVMOps(context.Context, string) (func(), error) {
	h.locked = true
	return nil, errors.New("reservation attempted")
}

func (h *reserveSpyHypervisor) NetResize(context.Context, string, netresize.Spec, netresize.Plumbing) (netresize.Result, error) {
	return netresize.Result{}, errors.New("no free address")
}
