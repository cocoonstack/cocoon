package vm

import (
	"github.com/projecteru2/core/log"
	"github.com/spf13/cobra"

	"github.com/cocoonstack/cocoon/api"
)

func (h Handler) ReconcileStaleCreate(cmd *cobra.Command, args []string) error {
	ctx, conf := h.Init(cmd)
	res, err := api.ReconcileStaleCreate(ctx, conf, args[0])
	return outputOrLog(cmd, res, err, func() {
		log.WithFunc("cmd.vm.reconcileStaleCreate").Infof(ctx, "%s: %s", args[0], res.Outcome)
	})
}
