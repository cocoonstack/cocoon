package daemon

import (
	"cmp"
	"fmt"
	"path/filepath"

	"github.com/spf13/cobra"

	"github.com/cocoonstack/cocoon/api"
	"github.com/cocoonstack/cocoon/cmd/cliutil"
	"github.com/cocoonstack/cocoon/config"
	cocoond "github.com/cocoonstack/cocoon/daemon"
)

const apiSockName = "cocoond.sock"

type Handler struct {
	cliutil.BaseHandler
}

func (h Handler) Run(cmd *cobra.Command, _ []string) error {
	ctx, conf := h.Init(cmd)
	dconf, err := daemonConfig(cmd, conf)
	if err != nil {
		return err
	}
	store, err := api.MetaStore(conf)
	if err != nil {
		return err
	}
	hypers, err := api.InitAllHypervisors(ctx, conf)
	if err != nil {
		return err
	}
	supervisors := make([]cocoond.Supervisor, 0, len(hypers))
	for _, hyper := range hypers {
		supervisors = append(supervisors, hyper)
	}
	return cocoond.New(dconf, store, supervisors).Run(ctx)
}

func daemonConfig(cmd *cobra.Command, conf *config.Config) (cocoond.Config, error) {
	interval, _ := cmd.Flags().GetDuration("reconcile-interval")
	if interval < 0 {
		return cocoond.Config{}, fmt.Errorf("--reconcile-interval must be >= 0, got %s", interval)
	}
	gcInterval, _ := cmd.Flags().GetDuration("gc-interval")
	if gcInterval < 0 {
		return cocoond.Config{}, fmt.Errorf("--gc-interval must be >= 0, got %s", gcInterval)
	}
	sockMode, _ := cmd.Flags().GetUint32("api-socket-mode")
	shutdownTimeout, _ := cmd.Flags().GetDuration("shutdown-timeout")
	if shutdownTimeout <= 0 {
		return cocoond.Config{}, fmt.Errorf("--shutdown-timeout must be > 0, got %s", shutdownTimeout)
	}

	addr := cmp.Or(cliutil.FlagStr(cmd, "api-socket"), filepath.Join(conf.RunDir, apiSockName))
	if cliutil.FlagBool(cmd, "no-api") {
		addr = ""
	}

	return cocoond.Config{
		Conf:              conf,
		ReconcileInterval: interval,
		GCInterval:        gcInterval,
		APIAddr:           addr,
		APISockMode:       sockMode,
		WriteAPI:          cliutil.FlagBool(cmd, "write-api"),
		ShutdownTimeout:   shutdownTimeout,
	}, nil
}
