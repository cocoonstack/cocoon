package vm

import (
	"github.com/spf13/cobra"

	"github.com/cocoonstack/cocoon/cmd/cliutil"
	cmdcore "github.com/cocoonstack/cocoon/cmd/core"
)

func (h Handler) Reseed(cmd *cobra.Command, args []string) error {
	ctx, conf := h.Init(cmd)
	ref := args[0]
	regenMachineID := cliutil.FlagBool(cmd, "machine-id")

	vm, err := h.resolveRunningVM(ctx, conf, "reseed", ref)
	if err != nil {
		return err
	}
	return cmdcore.ReseedVM(ctx, vm, regenMachineID)
}
