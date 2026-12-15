package api

import (
	"errors"
	"testing"
	"time"

	"github.com/cocoonstack/cocoon/hypervisor"
	"github.com/cocoonstack/cocoon/types"
)

func TestVMViewsListsOldestFirstAndMarksAGoneVMMStale(t *testing.T) {
	now := time.Now()
	views := VMViews([]*types.VM{
		{ID: "later", State: types.VMStateStopped, CreatedAt: now},
		{ID: "earlier", State: types.VMStateRunning, SocketPath: "/run/x.sock", CreatedAt: now.Add(-time.Minute)},
	})
	if views[0].ID != "earlier" || views[1].ID != "later" {
		t.Fatalf("order = %s, %s; want earlier, later", views[0].ID, views[1].ID)
	}
	if !views[0].Stale || views[0].State != types.VMStateStopped || views[0].SocketPath != "" {
		t.Errorf("a running record without a VMM = %+v, want stopped, stale and no socket", views[0])
	}
	if views[1].Stale {
		t.Error("a stopped record reads stale")
	}
}

func TestResolveVMIDTakesAFullIDOrAnExactName(t *testing.T) {
	conf := testConf(t)
	id := reserveVM(t, conf, func(*hypervisor.VMRecord) {})
	for _, ref := range []string{id, "vm-" + id[:8]} {
		if got, err := ResolveVMID(t.Context(), conf, ref); err != nil || got != id {
			t.Errorf("ResolveVMID(%q) = %q, %v; want %q", ref, got, err, id)
		}
	}
	if _, err := ResolveVMID(t.Context(), conf, id[:8]); !errors.Is(err, hypervisor.ErrNotFound) || err.Error() != "vm "+id[:8]+": vm not found" {
		t.Errorf("ResolveVMID(prefix) = %v, want ErrNotFound", err)
	}
}
