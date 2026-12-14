package vm

import (
	"cmp"

	"github.com/projecteru2/core/log"
	"github.com/spf13/cobra"

	"github.com/cocoonstack/cocoon/cmd/cliutil"
	cmdcore "github.com/cocoonstack/cocoon/cmd/core"
)

func (h Handler) Hibernate(cmd *cobra.Command, args []string) error {
	ctx, conf := h.Init(cmd)
	vmRef, name := args[0], cliutil.FlagStr(cmd, "name")
	snapID, snapBackend, err := cmdcore.HibernateVM(ctx, conf, vmRef, name, cliutil.FlagStr(cmd, "description"))
	if err != nil {
		return err
	}
	if cliutil.WantJSON(cmd) {
		return cliutil.OutputSavedSnapshot(ctx, snapBackend, snapID)
	}
	log.WithFunc("cmd.vm.hibernate").Infof(ctx, "VM hibernated; snapshot %s (resume: cocoon vm restore %s %s)", snapID, vmRef, cmp.Or(name, snapID))
	return nil
}
