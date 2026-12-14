package vm

import (
	"fmt"

	"github.com/projecteru2/core/log"
	"github.com/spf13/cobra"

	"github.com/cocoonstack/cocoon/api"
	"github.com/cocoonstack/cocoon/cmd/cliutil"
	"github.com/cocoonstack/cocoon/hypervisor"
	"github.com/cocoonstack/cocoon/types"
)

func (h Handler) Resize(cmd *cobra.Command, args []string) error {
	ctx, conf := h.Init(cmd)
	logger := log.WithFunc("cmd.vm.resize")
	spec, err := resizeSpecFromFlags(cmd)
	if err != nil {
		return err
	}
	before, vm, err := api.ResizeVM(ctx, conf, args[0], spec)
	if err != nil {
		return err
	}
	hints := api.ResizeHints(before, vm)
	return outputOrLog(cmd, vmWithHints{VM: vm, Hints: hints}, nil, func() {
		logger.Infof(ctx, "resized vm=%s cpu=%d memory=%s storage=%s; the next vm start cold-boots at this size",
			args[0], vm.Config.CPU, cliutil.FormatSize(vm.Config.Memory), cliutil.FormatSize(vm.Config.Storage))
		switch {
		case len(hints) > 0:
			logger.Warnf(ctx, "%s boots a cloud image: grow the partition and filesystem inside the guest, e.g. %s", args[0], hints[0])
		case vm.Config.Windows && vm.Config.ImageType == types.ImageTypeCloudImg && vm.Config.Storage > before.Config.Storage:
			logger.Warnf(ctx, "%s boots a Windows image: C: takes the new space only after the Recovery partition behind it is gone; the steps are in docs/windows.md, Growing the Disk", args[0])
		}
	})
}

func resizeSpecFromFlags(cmd *cobra.Command) (hypervisor.ResizeSpec, error) {
	spec := hypervisor.ResizeSpec{CPU: cliutil.FlagInt(cmd, "cpu")}
	var err error
	if spec.Memory, err = cliutil.FlagSize(cmd, "memory"); err != nil {
		return spec, err
	}
	if spec.Storage, err = cliutil.FlagSize(cmd, "storage"); err != nil {
		return spec, err
	}
	for name, zero := range map[string]bool{"cpu": spec.CPU == 0, "memory": spec.Memory == 0, "storage": spec.Storage == 0} {
		if zero && cmd.Flags().Changed(name) {
			return spec, fmt.Errorf("--%s must be above zero; leave the flag out to keep the current value", name)
		}
	}
	return spec, nil
}
