package vm

import (
	"cmp"
	"fmt"

	"github.com/projecteru2/core/log"
	"github.com/spf13/cobra"

	"github.com/cocoonstack/cocoon/cmd/cliutil"
	cmdcore "github.com/cocoonstack/cocoon/cmd/core"
	"github.com/cocoonstack/cocoon/types"
)

func (h Handler) Hibernate(cmd *cobra.Command, args []string) error {
	ctx, conf := h.Init(cmd)
	logger := log.WithFunc("cmd.vm.hibernate")
	vmRef := args[0]

	hyper, vm, err := cmdcore.FindVM(ctx, conf, vmRef)
	if err != nil {
		return fmt.Errorf("find VM %s: %w", vmRef, err)
	}
	snapBackend, err := cmdcore.InitSnapshot(ctx, conf)
	if err != nil {
		return err
	}
	// Fail on a taken name before the VM is even paused.
	name, description, err := cmdcore.SnapshotNameFlags(ctx, cmd, snapBackend)
	if err != nil {
		return err
	}

	logger.Infof(ctx, "hibernating VM %s ...", vmRef)
	// persist runs inside the pause window; the VMM dies only after it succeeds.
	var snapID string
	if err := hyper.Hibernate(ctx, vm.ID, func(cfg *types.SnapshotConfig, srcDir string) (pErr error) {
		snapID, pErr = cmdcore.PersistSnapshotDir(ctx, snapBackend, cfg, srcDir, name, description)
		return pErr
	}); err != nil {
		return err
	}
	if cliutil.WantJSON(cmd) {
		snap, inspectErr := snapBackend.Inspect(ctx, snapID)
		if inspectErr != nil {
			return fmt.Errorf("inspect hibernated snapshot %s: %w", snapID, inspectErr)
		}
		return cliutil.OutputJSON(snap)
	}
	logger.Infof(ctx, "VM hibernated; snapshot %s (resume: cocoon vm restore %s %s)", snapID, vmRef, cmp.Or(name, snapID))
	return nil
}
