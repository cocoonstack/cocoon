package vm

import (
	"cmp"
	"fmt"

	"github.com/projecteru2/core/log"
	"github.com/spf13/cobra"

	"github.com/cocoonstack/cocoon/api"
	"github.com/cocoonstack/cocoon/cmd/cliutil"
)

func (h Handler) Create(cmd *cobra.Command, args []string) error {
	ctx, conf := h.Init(cmd)
	req, err := createRequestFromFlags(cmd, args[0])
	if err != nil {
		return err
	}
	vm, err := api.CreateVM(ctx, conf, req)
	return outputOrLog(cmd, vm, err, func() {
		logger := log.WithFunc("cmd.vm.create")
		logger.Infof(ctx, "VM created: %s (name: %s, state: %s)", vm.ID, vm.Config.Name, vm.State)
		logger.Infof(ctx, "start with: cocoon vm start %s", vm.ID)
	})
}

func (h Handler) Run(cmd *cobra.Command, args []string) error {
	ctx, conf := h.Init(cmd)
	req, err := createRequestFromFlags(cmd, args[0])
	if err != nil {
		return err
	}
	vm, err := api.RunVM(ctx, conf, req)
	return outputOrLog(cmd, vm, err, func() {
		log.WithFunc("cmd.vm.run").Infof(ctx, "started: %s", vm.ID)
	})
}

func (h Handler) Clone(cmd *cobra.Command, args []string) error {
	ctx, conf := h.Init(cmd)
	fromDir, snapRef, err := snapshotSource(cmd, args, 0)
	if err != nil {
		return err
	}
	req, err := cloneRequestFromFlags(cmd)
	if err != nil {
		return err
	}
	req.FromDir, req.Snapshot = fromDir, snapRef
	res, err := api.CloneVM(ctx, conf, req)
	if res.VM == nil {
		return err
	}
	if cliutil.WantJSON(cmd) {
		return cmp.Or(cliutil.OutputJSON(res), err)
	}
	log.WithFunc("cmd.vm.clone").Infof(ctx, "VM cloned: %s (name: %s)", res.ID, res.Config.Name)
	printGuestHints(res.Hints)
	printPostCloneHints(res.VM)
	return err
}

func (h Handler) Restore(cmd *cobra.Command, args []string) error {
	if cliutil.FlagBool(cmd, "force") && cliutil.FlagStr(cmd, "from-dir") == "" {
		return fmt.Errorf("--force only applies with --from-dir")
	}
	ctx, conf := h.Init(cmd)
	fromDir, snapRef, err := snapshotSource(cmd, args, 1)
	if err != nil {
		return err
	}
	vm, err := api.RestoreVM(ctx, conf, api.RestoreRequest{
		VM:          args[0],
		FromDir:     fromDir,
		Snapshot:    snapRef,
		Force:       cliutil.FlagBool(cmd, "force"),
		RestoreMode: cliutil.FlagStr(cmd, "restore-mode"),
	})
	return outputOrLog(cmd, vm, err, func() {
		log.WithFunc("cmd.vm.restore").Infof(ctx, "VM %s restored (state: %s)", vm.ID, vm.State)
	})
}

func snapshotSource(cmd *cobra.Command, args []string, baseArgs int) (fromDir, snapRef string, err error) {
	fromDir = cliutil.FlagStr(cmd, "from-dir")
	if fromDir != "" {
		if len(args) > baseArgs {
			return "", "", fmt.Errorf("--from-dir and positional SNAPSHOT are mutually exclusive")
		}
		return fromDir, "", nil
	}
	if len(args) <= baseArgs {
		return "", "", fmt.Errorf("snapshot is required (or use --from-dir)")
	}
	return "", args[baseArgs], nil
}
