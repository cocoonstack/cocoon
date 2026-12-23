package api

import (
	"testing"

	"github.com/cocoonstack/cocoon/hypervisor"
	"github.com/cocoonstack/cocoon/types"
)

func TestSetCPUWeightOfAStoppedVM(t *testing.T) {
	conf := testConf(t)
	id := reserveVM(t, conf, func(r *hypervisor.VMRecord) {
		r.State, r.Config.CPU = types.VMStateStopped, 4
	})
	vm, err := SetCPUWeight(t.Context(), conf, id, 400)
	if err != nil || vm.ID != id || vm.Config.CPUWeight != 400 {
		t.Fatalf("SetCPUWeight = %+v, %v; want weight 400 on %s", vm, err, id)
	}
}
