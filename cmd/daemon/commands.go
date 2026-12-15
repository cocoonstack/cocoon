// Package daemon defines the cocoon daemon command, which runs the resident VM supervisor.
package daemon

import (
	"github.com/spf13/cobra"

	cocoond "github.com/cocoonstack/cocoon/daemon"
)

func Command(h Handler) *cobra.Command {
	cmd := &cobra.Command{
		Use:   "daemon",
		Short: "Supervise cocoon-managed VMs: adopt live VMMs, converge exits, retry pending network quiesce",
		Args:  cobra.NoArgs,
		RunE:  h.Run,
	}
	cmd.Flags().Duration("reconcile-interval", cocoond.DefaultReconcileInterval, "full reconcile pass cadence")
	cmd.Flags().Duration("gc-interval", 0, "sweep on this cadence in a background goroutine; 0 (default) leaves gc a CLI verb")
	cmd.Flags().String("api-socket", "", "API socket path (default: <run-dir>/cocoond.sock)")
	cmd.Flags().Bool("no-api", false, "disable the API")
	cmd.Flags().Uint32("api-socket-mode", 0, "API socket permission bits, octal with a leading 0 (default 0660)")
	cmd.Flags().Bool("write-api", false, "also serve the endpoints that change VMs, snapshots and images; anyone who can connect to the socket is then root-equivalent")
	cmd.Flags().Duration("shutdown-timeout", cocoond.DefaultShutdownTimeout, "on SIGTERM, wait this long for API requests in flight")
	return cmd
}
