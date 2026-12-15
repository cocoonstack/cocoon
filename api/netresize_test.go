package api

import (
	"errors"
	"testing"

	"github.com/cocoonstack/cocoon/hypervisor"
	"github.com/cocoonstack/cocoon/types"
	"github.com/cocoonstack/cocoon/utils"
)

func TestNetResizeRefusesAVMWithoutANetwork(t *testing.T) {
	conf := testConf(t)
	id := reserveVM(t, conf, func(r *hypervisor.VMRecord) { r.State = types.VMStateStopped })
	_, _, err := NetResizeVM(t.Context(), conf, id, 2)
	if want := "vm net: no network backend on VM; cannot resize"; !errors.Is(err, utils.ErrInvalid) || err.Error() != want {
		t.Fatalf("NetResizeVM = %v, want ErrInvalid with %q", err, want)
	}
}
