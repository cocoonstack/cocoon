package firecracker

import (
	"context"

	"github.com/cocoonstack/cocoon/hypervisor"
	"github.com/cocoonstack/cocoon/utils"
)

func (fc *Firecracker) Stop(ctx context.Context, refs []string) ([]string, error) {
	return fc.StopAll(ctx, refs, fc.stopHook())
}

func (fc *Firecracker) stopOneLocked(ctx context.Context, id string) error {
	return fc.StopOneLocked(ctx, id, fc.stopHook())
}

func (fc *Firecracker) stopHook() hypervisor.ProcessHook {
	return fc.GracefulStop(fc.conf.ForceStop(), fc.conf.StopTimeout(), sendCtrlAltDel, fc.forceTerminate)
}

func (fc *Firecracker) forceTerminate(ctx context.Context, sockPath string, pid int) error {
	return utils.TerminateProcess(ctx, pid, sockPath, fc.conf.TerminateGracePeriod())
}
