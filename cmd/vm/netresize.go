package vm

import (
	"github.com/projecteru2/core/log"
	"github.com/spf13/cobra"

	"github.com/cocoonstack/cocoon/cmd/cliutil"
	cmdcore "github.com/cocoonstack/cocoon/cmd/core"
	"github.com/cocoonstack/cocoon/extend/netresize"
)

type netResult struct {
	netresize.Result
	Hints []string `json:"hints,omitempty"`
}

func (h Handler) NetResize(cmd *cobra.Command, args []string) error {
	ctx, conf := h.Init(cmd)
	res, hints, err := cmdcore.NetResizeVM(ctx, conf, args[0], cliutil.FlagInt(cmd, "nics"))
	if err != nil {
		return err
	}
	return outputOrLog(cmd, netResult{Result: res, Hints: hints}, func() {
		logger := log.WithFunc("cmd.vm.net")
		logger.Infof(ctx, "resized %s: before=%d after=%d added=%d removed=%d",
			args[0], res.Before, res.After, len(res.Added), len(res.Removed))
		for _, w := range res.Warnings {
			logger.Warnf(ctx, "%s: %s", args[0], w)
		}
		printGuestHints(hints)
	})
}
