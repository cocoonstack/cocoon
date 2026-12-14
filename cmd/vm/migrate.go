package vm

import (
	"fmt"

	"github.com/projecteru2/core/log"
	"github.com/spf13/cobra"

	"github.com/cocoonstack/cocoon/cmd/cliutil"
	cmdcore "github.com/cocoonstack/cocoon/cmd/core"
	"github.com/cocoonstack/cocoon/hypervisor"
)

func (h Handler) MigrateCapture(cmd *cobra.Command, args []string) error {
	req := hypervisor.MigrateRequest{Series: cliutil.FlagStr(cmd, "series"), Final: cliutil.FlagBool(cmd, "final")}
	if req.Final && req.Series == "" {
		return fmt.Errorf("--final needs --series: the baseline is never the last round")
	}
	ctx, _, m, err := h.resolveAttacher[hypervisor.Migrator](cmd, args, "migrate capture", hypervisor.ErrMigrateUnsupported)
	if err != nil {
		return err
	}
	logger := log.WithFunc("cmd.vm.migrate.capture")
	round, err := m.MigrateCapture(ctx, args[0], req)
	if err != nil {
		return err
	}
	return outputOrLog(cmd, round, func() {
		logger.Infof(ctx, "series %s round %d in %s (paused: %t, %d files)", round.Series, round.Round, round.Dir, round.Paused, len(round.Files))
	})
}

func (h Handler) MigrateReceive(cmd *cobra.Command, _ []string) error {
	ctx, conf := h.Init(cmd)
	req, err := cloneRequestFromFlags(cmd)
	if err != nil {
		return err
	}
	req.FromDir, req.ID = cliutil.FlagStr(cmd, "from-dir"), cliutil.FlagStr(cmd, "id")
	vm, err := cmdcore.ReceiveVM(ctx, conf, req)
	if err != nil {
		return err
	}
	return outputOrLog(cmd, vm, func() {
		log.WithFunc("cmd.vm.migrate.receive").Infof(ctx, "VM received: %s (name: %s), guest paused; resume with: cocoon vm start %s", vm.ID, vm.Config.Name, vm.ID)
	})
}

func (h Handler) MigrateAbort(cmd *cobra.Command, args []string) error {
	ctx, _, m, err := h.resolveAttacher[hypervisor.Migrator](cmd, args, "migrate abort", hypervisor.ErrMigrateUnsupported)
	if err != nil {
		return err
	}
	return m.MigrateAbort(ctx, args[0], cliutil.FlagStr(cmd, "series"))
}
