package vm

import (
	"github.com/projecteru2/core/log"
	"github.com/spf13/cobra"

	"github.com/cocoonstack/cocoon/api"
	"github.com/cocoonstack/cocoon/extend/balloon"
)

func (h Handler) Balloon(cmd *cobra.Command, args []string) error {
	spec, err := balloon.ParseSpec(args[1])
	if err != nil {
		return err
	}
	ctx, conf := h.Init(cmd)
	res, err := api.BalloonVM(ctx, conf, args[0], spec)
	return outputOrLog(cmd, res, err, func() {
		log.WithFunc("cmd.vm.balloon").Infof(ctx, "set balloon target vm=%s target=%d default=%d", args[0], res.Target, res.Default)
	})
}
