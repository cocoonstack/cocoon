package vm

import (
	"github.com/projecteru2/core/log"
	"github.com/spf13/cobra"

	"github.com/cocoonstack/cocoon/api"
	"github.com/cocoonstack/cocoon/cgroup"
	"github.com/cocoonstack/cocoon/cmd/cliutil"
)

func (h Handler) Cgroup(cmd *cobra.Command, args []string) error {
	ctx, conf := h.Init(cmd)
	vm, err := api.SetCPUWeight(ctx, conf, args[0], cliutil.FlagInt(cmd, "cpu-weight"))
	return outputOrLog(cmd, vm, err, func() {
		log.WithFunc("cmd.vm.cgroup").Infof(ctx, "set cpu weight vm=%s weight=%d", args[0], cgroup.ResolveKnobs(&vm.Config.Config).Weight)
	})
}
