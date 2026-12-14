package vm

import (
	"cmp"
	"context"
	"fmt"

	"github.com/projecteru2/core/log"
	"github.com/spf13/cobra"

	"github.com/cocoonstack/cocoon/cmd/cliutil"
	cmdcore "github.com/cocoonstack/cocoon/cmd/core"
	"github.com/cocoonstack/cocoon/config"
	"github.com/cocoonstack/cocoon/hypervisor"
	"github.com/cocoonstack/cocoon/types"
)

type vmWithHints struct {
	*types.VM
	Hints []string `json:"hints,omitempty"`
}

func (h Handler) Create(cmd *cobra.Command, args []string) error {
	ctx, vm, _, err := h.createVM(cmd, args[0])
	if err != nil {
		return err
	}
	return outputOrLog(cmd, vm, func() {
		logger := log.WithFunc("cmd.vm.create")
		logger.Infof(ctx, "VM created: %s (name: %s, state: %s)", vm.ID, vm.Config.Name, vm.State)
		logger.Infof(ctx, "start with: cocoon vm start %s", vm.ID)
	})
}

func (h Handler) Run(cmd *cobra.Command, args []string) error {
	ctx, vm, hyper, err := h.createVM(cmd, args[0])
	if err != nil {
		return err
	}
	logger := log.WithFunc("cmd.vm.run")
	logger.Infof(ctx, "VM created: %s (name: %s)", vm.ID, vm.Config.Name)

	started, err := hyper.Start(ctx, []string{vm.ID})
	if err != nil {
		return fmt.Errorf("start VM %s: %w", vm.ID, err)
	}
	if cliutil.WantJSON(cmd) {
		return cliutil.OutputJSON(cmdcore.RefreshVM(ctx, hyper, vm))
	}
	for _, id := range started {
		logger.Infof(ctx, "started: %s", id)
	}
	return nil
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
	vm, hints, err := cmdcore.CloneVM(ctx, conf, req)
	if vm == nil {
		return err
	}
	if cliutil.WantJSON(cmd) {
		return cmp.Or(cliutil.OutputJSON(vmWithHints{VM: vm, Hints: hints}), err)
	}
	log.WithFunc("cmd.vm.clone").Infof(ctx, "VM cloned: %s (name: %s)", vm.ID, vm.Config.Name)
	printGuestHints(hints)
	printPostCloneHints(vm)
	return err
}

func (h Handler) Restore(cmd *cobra.Command, args []string) error {
	ctx, conf := h.Init(cmd)
	fromDir, snapRef, err := snapshotSource(cmd, args, 1)
	if err != nil {
		return err
	}
	vm, err := cmdcore.RestoreVM(ctx, conf, cmdcore.RestoreRequest{
		VM:          args[0],
		FromDir:     fromDir,
		Snapshot:    snapRef,
		Force:       cliutil.FlagBool(cmd, "force"),
		RestoreMode: cliutil.FlagStr(cmd, "restore-mode"),
	})
	if err != nil {
		return err
	}
	return outputOrLog(cmd, vm, func() {
		log.WithFunc("cmd.vm.restore").Infof(ctx, "VM %s restored (state: %s)", vm.ID, vm.State)
	})
}

func (h Handler) createVM(cmd *cobra.Command, image string) (context.Context, *types.VM, hypervisor.Hypervisor, error) {
	ctx, conf := h.Init(cmd)
	vmCfg, err := vmConfigFromFlags(cmd, image)
	if err != nil {
		return nil, nil, nil, err
	}
	vm, hyper, err := cmdcore.CreateVM(ctx, conf, cmdcore.CreateRequest{
		Config:     vmCfg,
		Hypervisor: hypervisorFromFlags(cmd, conf),
		NICs:       cliutil.FlagInt(cmd, "nics"),
		Bridge:     cliutil.FlagStr(cmd, "bridge"),
	})
	return ctx, vm, hyper, err
}

func hypervisorFromFlags(cmd *cobra.Command, conf *config.Config) config.HypervisorType {
	if cliutil.FlagBool(cmd, "fc") {
		return config.HypervisorFirecracker
	}
	return conf.Hypervisor()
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
