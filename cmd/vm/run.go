package vm

import (
	"cmp"
	"fmt"

	"github.com/projecteru2/core/log"
	"github.com/spf13/cobra"

	"github.com/cocoonstack/cocoon/api"
	"github.com/cocoonstack/cocoon/cmd/cliutil"
	"github.com/cocoonstack/cocoon/config"
	"github.com/cocoonstack/cocoon/types"
)

type vmWithHints struct {
	*types.VM
	Hints []string `json:"hints,omitempty"`
}

func (h Handler) Create(cmd *cobra.Command, args []string) error {
	ctx, conf := h.Init(cmd)
	req, err := createRequestFromFlags(cmd, conf, args[0])
	if err != nil {
		return err
	}
	vm, err := api.CreateVM(ctx, conf, req)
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
	ctx, conf := h.Init(cmd)
	req, err := createRequestFromFlags(cmd, conf, args[0])
	if err != nil {
		return err
	}
	vm, err := api.RunVM(ctx, conf, req)
	if err != nil {
		return err
	}
	return outputOrLog(cmd, vm, func() {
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
	vm, hints, err := api.CloneVM(ctx, conf, req)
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
	vm, err := api.RestoreVM(ctx, conf, api.RestoreRequest{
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

func createRequestFromFlags(cmd *cobra.Command, conf *config.Config, image string) (api.CreateRequest, error) {
	vmCfg, err := vmConfigFromFlags(cmd, image)
	if err != nil {
		return api.CreateRequest{}, err
	}
	return api.CreateRequest{
		Config:     vmCfg,
		Hypervisor: hypervisorFromFlags(cmd, conf),
		NICs:       cliutil.FlagInt(cmd, "nics"),
		Bridge:     cliutil.FlagStr(cmd, "bridge"),
	}, nil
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
