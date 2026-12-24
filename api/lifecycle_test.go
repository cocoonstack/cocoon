package api

import (
	"errors"
	"os"
	"os/exec"
	"strings"
	"testing"

	"github.com/cocoonstack/cocoon/hypervisor"
	"github.com/cocoonstack/cocoon/types"
	"github.com/cocoonstack/cocoon/utils"
)

func TestRunningVMRejectsARecordWhoseVMMIsGone(t *testing.T) {
	conf := testConf(t)
	id := reserveVM(t, conf, func(r *hypervisor.VMRecord) { r.State = types.VMStateRunning })
	_, err := RunningVM(t.Context(), conf, "exec", id)
	if !errors.Is(err, hypervisor.ErrNotRunning) {
		t.Fatalf("err = %v, want ErrNotRunning for a running record with no VMM", err)
	}
}

func TestStartVMsRoutesEachRefToItsBackend(t *testing.T) {
	conf := testConf(t)
	ids, err := StartVMs(t.Context(), conf, []string{"ghost"})
	if !errors.Is(err, hypervisor.ErrNotFound) || ids != nil {
		t.Fatalf("StartVMs(ghost) = %v, %v; want nil IDs and ErrNotFound", ids, err)
	}

	ch := reserveVM(t, conf, func(*hypervisor.VMRecord) {})
	conf.UseFirecracker = true
	fc := reserveVM(t, conf, func(*hypervisor.VMRecord) {})
	for backend, id := range map[string]string{"cloud-hypervisor": ch, "firecracker": fc} {
		ids, err = StartVMs(t.Context(), conf, []string{id})
		if !errors.Is(err, hypervisor.ErrStateConflict) || !strings.HasPrefix(err.Error(), "start: ") {
			t.Fatalf("%s: err = %v, want a state conflict that names the verb", backend, err)
		}
		if ids == nil || len(ids) != 0 {
			t.Errorf("%s: IDs = %#v, want an empty list from a batch that ran", backend, ids)
		}
	}
}

func TestStopVMsRefusesForceWithNoEscalateBeforeResolvingAnyRef(t *testing.T) {
	ids, err := StopVMs(t.Context(), testConf(t), []string{"ghost"}, hypervisor.StopSpec{Force: true, NoEscalate: true})
	if !errors.Is(err, utils.ErrInvalid) || ids != nil {
		t.Fatalf("StopVMs = %v, %v; want nil IDs and ErrInvalid", ids, err)
	}
}

func TestReconcileStaleCreateReportsAnUnknownVM(t *testing.T) {
	res, err := ReconcileStaleCreate(t.Context(), testConf(t), "ghost")
	if err != nil || res != (StaleCreateResult{Outcome: hypervisor.StaleCreateNotFound}) {
		t.Fatalf("ReconcileStaleCreate = %+v, %v; want no ID and %q", res, err, hypervisor.StaleCreateNotFound)
	}
}

func TestReconcileStateClearsRuntimePathsOnStaleRunning(t *testing.T) {
	exited := exec.Command("true")
	if err := exited.Run(); err != nil {
		t.Fatalf("run true: %v", err)
	}
	vm := &types.VM{
		State:       types.VMStateRunning,
		PID:         exited.Process.Pid,
		SocketPath:  "/run/api.sock",
		VsockSocket: "/run/vsock.uds",
		ConsolePath: "/dev/pts/3",
	}
	if got, stale := reconcileState(vm); got != types.VMStateStopped || !stale {
		t.Fatalf("reconcileState = %q, %v; want stopped, stale", got, stale)
	}
	if vm.PID != 0 || vm.SocketPath != "" || vm.VsockSocket != "" || vm.ConsolePath != "" {
		t.Errorf("stale-running VM keeps runtime fields: pid=%d socket=%q vsock=%q console=%q",
			vm.PID, vm.SocketPath, vm.VsockSocket, vm.ConsolePath)
	}

	alive := &types.VM{State: types.VMStateRunning, PID: os.Getpid(), ConsolePath: "/dev/pts/3"}
	if got, stale := reconcileState(alive); got != types.VMStateRunning || stale {
		t.Fatalf("reconcileState = %q, %v; want running, live", got, stale)
	}
	if alive.ConsolePath == "" {
		t.Error("live VM lost its console path")
	}
}
