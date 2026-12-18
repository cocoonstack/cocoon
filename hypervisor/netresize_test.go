package hypervisor

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"slices"
	"testing"

	"github.com/cocoonstack/cocoon/extend/netresize"
	"github.com/cocoonstack/cocoon/network"
	"github.com/cocoonstack/cocoon/types"
)

func TestReconcileOrphanNICs(t *testing.T) {
	dev := &fakeNICDevices{live: []LiveNIC{{ID: "nic-0", Index: 0}, {ID: "nic-1", Index: 1}, {ID: "nic-x", Index: -1}}}
	plumbing := &stubPlumbing{}
	if err := reconcileOrphanNICs(t.Context(), dev, "vm1", dev.live, 1, plumbing); err != nil {
		t.Fatalf("reconcileOrphanNICs: %v", err)
	}
	if !slices.Equal(dev.removed, []string{"nic-1", "nic-x"}) {
		t.Fatalf("removed = %v, want the unrecorded slot and the unplaceable device", dev.removed)
	}
	if !slices.Equal(plumbing.removed, []int{1}) {
		t.Fatalf("plumbing.removed = %v, want only host slot 1 reclaimed", plumbing.removed)
	}
}

func TestReconcileOrphanNICsReclaimsSlotOnlyWhenEjectIsPending(t *testing.T) {
	dev := &fakeNICDevices{live: []LiveNIC{{ID: "nic-1", Index: 1}}, removeErr: fmt.Errorf("wait eject: %w", ErrEjectPending)}
	plumbing := &stubPlumbing{}
	if err := reconcileOrphanNICs(t.Context(), dev, "vm1", dev.live, 0, plumbing); err == nil {
		t.Fatal("a pending eject must still surface an error")
	}
	if !slices.Equal(plumbing.removed, []int{1}) {
		t.Fatalf("plumbing.removed = %v, want host slot 1 reclaimed while the eject is pending", plumbing.removed)
	}

	dev = &fakeNICDevices{live: []LiveNIC{{ID: "nic-1", Index: 1}}, removeErr: errors.New("vmm refused")}
	plumbing = &stubPlumbing{}
	if err := reconcileOrphanNICs(t.Context(), dev, "vm1", dev.live, 0, plumbing); err == nil {
		t.Fatal("a refused removal must surface an error")
	}
	if len(plumbing.removed) != 0 {
		t.Fatalf("plumbing.removed = %v, want the slot kept while the device is still attached", plumbing.removed)
	}
}

func TestResolveFailedPersist(t *testing.T) {
	b := newNetTestBackend(t)
	ctx := t.Context()
	nc := &types.NetworkConfig{MAC: "aa:bb:cc:dd:ee:01", TAP: "tap-vm1-0"}
	dev := &fakeNICDevices{}
	plumbing := &stubPlumbing{}
	seedNetVM(t, b, "vm1", nc)

	committed, err := b.resolveFailedPersist(ctx, dev, plumbing, "vm1", nc, "nic-0", 0)
	if err != nil || !committed {
		t.Fatalf("committed write must keep the device: committed=%v err=%v", committed, err)
	}
	if len(dev.removed) != 0 || len(plumbing.removed) != 0 {
		t.Fatal("no teardown may run when the record carries the NIC")
	}

	if err := b.UpdateRecord(ctx, "vm1", func(r *VMRecord) error {
		r.NetworkConfigs = nil
		return nil
	}); err != nil {
		t.Fatalf("truncate: %v", err)
	}
	committed, err = b.resolveFailedPersist(ctx, dev, plumbing, "vm1", nc, "nic-0", 0)
	if err != nil || committed {
		t.Fatalf("conclusive miss must report uncommitted: committed=%v err=%v", committed, err)
	}
	if !slices.Equal(dev.removed, []string{"nic-0"}) || !slices.Equal(plumbing.removed, []int{0}) {
		t.Fatalf("removed=%v plumbing=%v, want the half-added device and nic 0 torn down", dev.removed, plumbing.removed)
	}
}

func TestNetResizeRemoveResumesWithoutLiveDevice(t *testing.T) {
	b := newNetTestBackend(t)
	ctx := t.Context()
	seedNetVM(t, b, "vm7", &types.NetworkConfig{MAC: "aa:bb:cc:dd:ee:07", TAP: "tap-vm7-0"})
	rec := recordOf(t, b, "vm7")
	res, err := b.netResizeRemove(ctx, "vm7", rec, nil, &fakeNICDevices{}, &stubPlumbing{}, 0, netresize.Result{Before: 1, After: 1})
	if err != nil {
		t.Fatalf("resume remove must not error on a missing live device: %v", err)
	}
	if res.After != 0 || len(res.Removed) != 1 {
		t.Fatalf("res = %+v, want the NIC removed and After=0", res)
	}
	fresh := recordOf(t, b, "vm7")
	if len(fresh.NetworkConfigs) != 0 {
		t.Fatalf("record still carries %d NICs, want the stale NIC truncated", len(fresh.NetworkConfigs))
	}
}

func TestNetResizeRemoveKeepsTheSlotWhenHostPlumbingFails(t *testing.T) {
	b := newNetTestBackend(t)
	ctx := t.Context()
	seedNetVM(t, b, "vm8", &types.NetworkConfig{TAP: "tap-vm8-0"}, &types.NetworkConfig{TAP: "tap-vm8-1"}, &types.NetworkConfig{TAP: "tap-vm8-2"})
	dev := &fakeNICDevices{live: []LiveNIC{{ID: "_net0", Index: 0}, {ID: "_net1", Index: 1}, {ID: "_net2", Index: 2}}}
	plumbing := &stubPlumbing{removeErr: errors.New("cni del failed")}
	if _, err := b.NetResizeWith(ctx, "vm8", recordOf(t, b, "vm8"), dev, plumbing, 1); err == nil {
		t.Fatal("NetResizeWith = nil, want the host plumbing error")
	}
	if n := len(recordOf(t, b, "vm8").NetworkConfigs); n != 3 {
		t.Fatalf("record carries %d NICs, want 3 so the retry finds the slot", n)
	}
	dev.live, plumbing.removeErr = dev.live[:2], nil
	res, err := b.NetResizeWith(ctx, "vm8", recordOf(t, b, "vm8"), dev, plumbing, 1)
	if err != nil {
		t.Fatalf("retry: %v", err)
	}
	if n := len(recordOf(t, b, "vm8").NetworkConfigs); res.After != 1 || n != 1 || !slices.Equal(plumbing.removed, []int{2, 2, 1}) {
		t.Fatalf("res=%+v record=%d plumbing=%v, want the retry to finish slot 2 then remove slot 1", res, n, plumbing.removed)
	}
}

func TestNetResizeWithShrinksBootNICs(t *testing.T) {
	b := newNetTestBackend(t)
	ctx := t.Context()
	seedNetVM(t, b, "vm5", &types.NetworkConfig{TAP: "tap-vm5-0"}, &types.NetworkConfig{TAP: "tap-vm5-1"})
	rec := recordOf(t, b, "vm5")
	dev := &fakeNICDevices{live: []LiveNIC{{ID: "_net0", Index: 0}, {ID: "_net1", Index: 1}}}
	plumbing := &stubPlumbing{}
	res, err := b.NetResizeWith(ctx, "vm5", rec, dev, plumbing, 1)
	if err != nil {
		t.Fatalf("NetResizeWith: %v", err)
	}
	if res.After != 1 || !slices.Equal(dev.removed, []string{"_net1"}) || !slices.Equal(plumbing.removed, []int{1}) {
		t.Fatalf("res=%+v removed=%v plumbing=%v, want the boot-time NIC 1 ejected and its slot torn down", res, dev.removed, plumbing.removed)
	}
}

func TestNetResizeWithAddsAndPersists(t *testing.T) {
	b := newNetTestBackend(t)
	ctx := t.Context()
	seedNetVM(t, b, "vm2", &types.NetworkConfig{MAC: "aa:bb:cc:dd:ee:01", TAP: "tap-vm2-0"})
	rec := recordOf(t, b, "vm2")
	dev := &fakeNICDevices{live: []LiveNIC{{ID: "nic-0", Index: 0}}}
	plumbing := &stubPlumbing{macs: []string{"aa:bb:cc:dd:ee:02", "aa:bb:cc:dd:ee:03"}}

	res, err := b.NetResizeWith(ctx, "vm2", rec, dev, plumbing, 3)
	if err != nil {
		t.Fatalf("NetResizeWith: %v", err)
	}
	if res.Before != 1 || res.After != 3 || len(res.Added) != 2 || res.Added[1].Index != 2 {
		t.Fatalf("res = %+v, want two NICs added at indices 1 and 2", res)
	}
	if !slices.Equal(dev.added, []int{1, 2}) {
		t.Fatalf("device adds = %v, want indices 1 and 2", dev.added)
	}
	if !slices.Equal(plumbing.queues, []int{4, 4}) {
		t.Fatalf("tap queues = %v, want the device's queue rule applied to every new slot", plumbing.queues)
	}
	fresh := recordOf(t, b, "vm2")
	if len(fresh.NetworkConfigs) != 3 || fresh.NetworkConfigs[2].MAC != "aa:bb:cc:dd:ee:03" {
		t.Fatalf("record NICs = %+v, want three with the new MACs persisted", fresh.NetworkConfigs)
	}
}

func TestNetResizeAddRollsBackHostSlotOnDeviceFailure(t *testing.T) {
	b := newNetTestBackend(t)
	ctx := t.Context()
	seedNetVM(t, b, "vm3", &types.NetworkConfig{MAC: "aa:bb:cc:dd:ee:01", TAP: "tap-vm3-0"})
	rec := recordOf(t, b, "vm3")
	dev := &fakeNICDevices{live: []LiveNIC{{ID: "nic-0", Index: 0}}, addErr: errors.New("vmm rejected")}
	plumbing := &stubPlumbing{macs: []string{"aa:bb:cc:dd:ee:02"}}
	if _, err := b.NetResizeWith(ctx, "vm3", rec, dev, plumbing, 2); err == nil {
		t.Fatal("a device add failure must surface")
	}
	if !slices.Equal(plumbing.removed, []int{1}) {
		t.Fatalf("plumbing.removed = %v, want the fresh host slot 1 rolled back", plumbing.removed)
	}
	fresh := recordOf(t, b, "vm3")
	if len(fresh.NetworkConfigs) != 1 {
		t.Fatalf("record NICs = %d, want the failed NIC never persisted", len(fresh.NetworkConfigs))
	}
}

func TestNetResizeWithPersistsTheNetworkOfTheFirstNIC(t *testing.T) {
	for _, tt := range []struct {
		name      string
		persisted string
		want      string
	}{
		{name: "created without NICs", want: "cni-a"},
		{name: "network already recorded", persisted: "cni-b", want: "cni-b"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			b := newNetTestBackend(t)
			ctx := t.Context()
			seedNetVM(t, b, "vm4")
			if err := b.UpdateRecord(ctx, "vm4", func(r *VMRecord) error {
				r.Config.Network = tt.persisted
				return nil
			}); err != nil {
				t.Fatalf("seed network: %v", err)
			}
			rec := recordOf(t, b, "vm4")
			if _, err := b.NetResizeWith(ctx, "vm4", rec, &fakeNICDevices{}, &stubPlumbing{defaultNetwork: "cni-a"}, 1); err != nil {
				t.Fatalf("NetResizeWith: %v", err)
			}
			fresh := recordOf(t, b, "vm4")
			if fresh.Config.Network != tt.want {
				t.Fatalf("record network = %q, want %q", fresh.Config.Network, tt.want)
			}
		})
	}
}

func TestNICPersisted(t *testing.T) {
	rec := &VMRecord{NetworkConfigs: []*types.NetworkConfig{{TAP: "tap-vm1-0"}}}
	if !nicPersisted(rec, "tap-vm1-0") {
		t.Fatal("committed NIC must be detected (keep device, do not tear down)")
	}
	if nicPersisted(rec, "tap-vm1-1") {
		t.Fatal("an unpersisted TAP must roll back")
	}
	if nicPersisted(nil, "tap-vm1-0") {
		t.Fatal("a missing record is not a commit")
	}
}

type fakeNICDevices struct {
	live      []LiveNIC
	added     []int
	removed   []string
	addErr    error
	removeErr error
}

func (f *fakeNICDevices) LiveNICs(context.Context) ([]LiveNIC, error) { return f.live, nil }

func (f *fakeNICDevices) AddNIC(_ context.Context, index int, nc *types.NetworkConfig) (string, error) {
	if f.addErr != nil {
		return "", f.addErr
	}
	f.added = append(f.added, index)
	id := "nic-" + nc.TAP
	f.live = append(f.live, LiveNIC{ID: id, Index: index})
	return id, nil
}

func (f *fakeNICDevices) RemoveNIC(_ context.Context, id string) error {
	f.removed = append(f.removed, id)
	return f.removeErr
}

func (f *fakeNICDevices) TAPQueues(int) int { return 4 }

type stubPlumbing struct {
	defaultNetwork string
	macs           []string
	removed        []int
	queues         []int
	removeErr      error
}

func (p *stubPlumbing) Add(_ context.Context, vmID string, vmCfg *types.VMConfig, specs ...network.AddSpec) ([]*types.NetworkConfig, error) {
	vmCfg.Network = cmp.Or(vmCfg.Network, p.defaultNetwork)
	out := make([]*types.NetworkConfig, 0, len(specs))
	for _, spec := range specs {
		p.queues = append(p.queues, spec.Queues)
		mac := "de:ad:be:ef:00:00"
		if len(p.macs) > 0 {
			mac, p.macs = p.macs[0], p.macs[1:]
		}
		out = append(out, &types.NetworkConfig{TAP: network.TAPName("tap", vmID, spec.Index), MAC: mac})
	}
	return out, nil
}

func (p *stubPlumbing) Remove(_ context.Context, _ string, index int) error {
	p.removed = append(p.removed, index)
	return p.removeErr
}

func newNetTestBackend(t *testing.T) *Backend {
	t.Helper()
	cfg := newDiskStubConfig(t)
	b, err := NewBackend("test-hv", cfg, nil, newTestMetaStore(t, "test-hv", cfg.indexFile, cfg.indexLock))
	if err != nil {
		t.Fatalf("NewBackend: %v", err)
	}
	return b
}

func seedNetVM(t *testing.T, b *Backend, id string, ncs ...*types.NetworkConfig) {
	t.Helper()
	ctx := t.Context()
	dir := t.TempDir()
	if err := b.ReserveVM(ctx, id, &types.VMConfig{}, nil, filepath.Join(dir, "run"), filepath.Join(dir, "log")); err != nil {
		t.Fatalf("seed reserve: %v", err)
	}
	if err := b.UpdateRecord(ctx, id, func(r *VMRecord) error {
		r.State = types.VMStateCreated
		r.NetworkConfigs = ncs
		return nil
	}); err != nil {
		t.Fatalf("seed record: %v", err)
	}
}
