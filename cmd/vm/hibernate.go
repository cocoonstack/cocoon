package vm

import (
	"cmp"

	"github.com/projecteru2/core/log"
	"github.com/spf13/cobra"

	"github.com/cocoonstack/cocoon/api"
	"github.com/cocoonstack/cocoon/cmd/cliutil"
)

func (h Handler) Hibernate(cmd *cobra.Command, args []string) error {
	ctx, conf := h.Init(cmd)
	vmRef, name := args[0], cliutil.FlagStr(cmd, "name")
	snapID, err := api.HibernateVM(ctx, conf, vmRef, name, cliutil.FlagStr(cmd, "description"))
	if err != nil {
		return err
	}
	if cliutil.WantJSON(cmd) {
		snap, err := api.SavedSnapshot(ctx, conf, snapID)
		if err != nil {
			return err
		}
		return cliutil.OutputJSON(snap)
	}
	log.WithFunc("cmd.vm.hibernate").Infof(ctx, "VM hibernated; snapshot %s (resume: cocoon vm restore %s %s)", snapID, vmRef, cmp.Or(name, snapID))
	return nil
}
