package vm

import (
	"github.com/projecteru2/core/log"
	"github.com/spf13/cobra"

	"github.com/cocoonstack/cocoon/api"
	"github.com/cocoonstack/cocoon/hypervisor"
)

type staleCreateResult struct {
	ID      string                        `json:"id,omitempty"`
	Outcome hypervisor.StaleCreateOutcome `json:"outcome"`
}

func (h Handler) ReconcileStaleCreate(cmd *cobra.Command, args []string) error {
	ctx, conf := h.Init(cmd)
	id, outcome, err := api.ReconcileStaleCreate(ctx, conf, args[0])
	if err != nil {
		return err
	}
	return outputOrLog(cmd, staleCreateResult{ID: id, Outcome: outcome}, func() {
		log.WithFunc("cmd.vm.reconcileStaleCreate").Infof(ctx, "%s: %s", args[0], outcome)
	})
}
