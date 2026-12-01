package firecracker

import (
	"context"

	"github.com/cocoonstack/cocoon/utils"
)

func (fc *Firecracker) forceTerminate(ctx context.Context, sockPath string, pid int) error {
	return utils.TerminateProcess(ctx, pid, sockPath, fc.conf.TerminateGracePeriod())
}
