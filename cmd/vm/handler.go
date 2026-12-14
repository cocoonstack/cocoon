package vm

import (
	"github.com/spf13/cobra"

	"github.com/cocoonstack/cocoon/cmd/cliutil"
)

type Handler struct {
	cliutil.BaseHandler
}

func outputOrLog(cmd *cobra.Command, out any, logFn func()) error {
	if cliutil.WantJSON(cmd) {
		return cliutil.OutputJSON(out)
	}
	logFn()
	return nil
}
