package api

import (
	"testing"

	"github.com/cocoonstack/cocoon/hypervisor"
	"github.com/cocoonstack/cocoon/types"
)

func TestSetCPUWeightOfAVMWithoutAVMM(t *testing.T) {
	for _, state := range []types.VMState{types.VMStateStopped, types.VMStateRunning} {
		t.Run(string(state), func(t *testing.T) {
			conf := testConf(t)
			id := reserveVM(t, conf, func(r *hypervisor.VMRecord) {
				r.State, r.Config.CPU = state, 4
			})
			vm, err := SetCPUWeight(t.Context(), conf, id, 400)
			if err != nil || vm.ID != id || vm.State != types.VMStateStopped || vm.Config.CPUWeight != 400 {
				t.Fatalf("SetCPUWeight = %+v, %v; want weight 400 on %s, stopped", vm, err, id)
			}
		})
	}
}
