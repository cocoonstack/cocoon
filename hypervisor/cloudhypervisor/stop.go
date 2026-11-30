package cloudhypervisor

import (
	"context"

	"github.com/cocoonstack/cocoon/hypervisor"
	"github.com/cocoonstack/cocoon/utils"
)

func (ch *CloudHypervisor) Stop(ctx context.Context, refs []string) ([]string, error) {
	return ch.StopAll(ctx, refs, ch.stopHook())
}

func (ch *CloudHypervisor) stopOneLocked(ctx context.Context, id string) error {
	return ch.StopOneLocked(ctx, id, ch.stopHook())
}

func (ch *CloudHypervisor) stopHook() hypervisor.ProcessHook {
	return ch.GracefulStop(ch.conf.ForceStop(), ch.conf.StopTimeout(), powerButton, ch.forceTerminate)
}

func (ch *CloudHypervisor) forceTerminate(ctx context.Context, socketPath string, pid int) error {
	return utils.TerminateProcess(ctx, pid, socketPath, vmTeardownBudget+ch.conf.TerminateGracePeriod())
}
