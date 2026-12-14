package api

import (
	"errors"
	"os"
	"os/exec"
	"strings"
	"testing"

	"github.com/cocoonstack/cocoon/config"
	"github.com/cocoonstack/cocoon/hypervisor"
	"github.com/cocoonstack/cocoon/hypervisor/cloudhypervisor"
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
	id := reserveVM(t, conf, func(*hypervisor.VMRecord) {})

	ids, err := StartVMs(t.Context(), conf, []string{"ghost"})
	if !errors.Is(err, hypervisor.ErrNotFound) || ids != nil {
		t.Fatalf("StartVMs(ghost) = %v, %v; want nil IDs and ErrNotFound", ids, err)
	}

	ids, err = StartVMs(t.Context(), conf, []string{id})
	if !errors.Is(err, hypervisor.ErrStateConflict) || !strings.HasPrefix(err.Error(), "start: ") {
		t.Fatalf("err = %v, want a state conflict that names the verb", err)
	}
	if ids == nil || len(ids) != 0 {
		t.Errorf("IDs = %#v, want an empty list from a batch that ran", ids)
	}
}

func TestReconcileStaleCreateReportsAnUnknownVM(t *testing.T) {
	id, outcome, err := ReconcileStaleCreate(t.Context(), testConf(t), "ghost")
	if err != nil || id != "" || outcome != hypervisor.StaleCreateNotFound {
		t.Fatalf("ReconcileStaleCreate = %q, %q, %v; want no ID and %q", id, outcome, err, hypervisor.StaleCreateNotFound)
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
	if got, stale := ReconcileState(vm); got != types.VMStateStopped || !stale {
		t.Fatalf("ReconcileState = %q, %v; want stopped, stale", got, stale)
	}
	if vm.PID != 0 || vm.SocketPath != "" || vm.VsockSocket != "" || vm.ConsolePath != "" {
		t.Errorf("stale-running VM keeps runtime fields: pid=%d socket=%q vsock=%q console=%q",
			vm.PID, vm.SocketPath, vm.VsockSocket, vm.ConsolePath)
	}

	alive := &types.VM{State: types.VMStateRunning, PID: os.Getpid(), ConsolePath: "/dev/pts/3"}
	if got, stale := ReconcileState(alive); got != types.VMStateRunning || stale {
		t.Fatalf("ReconcileState = %q, %v; want running, live", got, stale)
	}
	if alive.ConsolePath == "" {
		t.Error("live VM lost its console path")
	}
}

// reserveVM records a Cloud Hypervisor VM in Creating, then applies change to the record.
func reserveVM(t *testing.T, conf *config.Config, change func(*hypervisor.VMRecord)) string {
	t.Helper()
	hyper, err := initHypervisor(t.Context(), conf, config.HypervisorCloudHypervisor)
	if err != nil {
		t.Fatalf("init hypervisor: %v", err)
	}
	id := utils.GenerateID()
	if err := hyper.PrereserveVM(t.Context(), id, &types.VMConfig{Name: "vm-" + id[:8]}, nil); err != nil {
		t.Fatalf("reserve: %v", err)
	}
	if err := hyper.(*cloudhypervisor.CloudHypervisor).UpdateRecord(t.Context(), id, func(r *hypervisor.VMRecord) error {
		change(r)
		return nil
	}); err != nil {
		t.Fatalf("update record: %v", err)
	}
	return id
}
