package cloudhypervisor

import (
	"context"

	"github.com/cocoonstack/cocoon/utils"
)

func (ch *CloudHypervisor) forceTerminate(ctx context.Context, socketPath string, pid int) error {
	return utils.TerminateProcess(ctx, pid, socketPath, vmTeardownBudget+ch.conf.TerminateGracePeriod())
}
