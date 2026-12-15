package api

import (
	"bytes"
	"errors"
	"testing"

	"github.com/cocoonstack/cocoon/hypervisor"
	"github.com/cocoonstack/cocoon/types"
	"github.com/cocoonstack/cocoon/utils"
)

func TestRestoreRefusesASnapshotOfAnotherVM(t *testing.T) {
	conf := testConf(t)
	id := reserveVM(t, conf, func(r *hypervisor.VMRecord) { r.State = types.VMStateStopped })
	snaps, err := initSnapshot(t.Context(), conf)
	if err != nil {
		t.Fatalf("init snapshot: %v", err)
	}
	if _, err = snaps.Create(t.Context(), &types.SnapshotConfig{Name: "other"}, bytes.NewReader(make([]byte, 1024))); err != nil {
		t.Fatalf("create snapshot: %v", err)
	}
	_, err = RestoreVM(t.Context(), conf, RestoreRequest{VM: id, Snapshot: "other"})
	if want := "snapshot other does not belong to VM " + id; !errors.Is(err, utils.ErrInvalid) || err.Error() != want {
		t.Fatalf("RestoreVM = %v, want ErrInvalid with %q", err, want)
	}
}
