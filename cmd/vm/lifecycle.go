package vm

import (
	"cmp"
	"context"
	"fmt"
	"os"
	"time"

	"github.com/moby/term"
	"github.com/projecteru2/core/log"
	"github.com/spf13/cobra"

	"github.com/cocoonstack/cocoon/api"
	"github.com/cocoonstack/cocoon/cmd/cliutil"
	"github.com/cocoonstack/cocoon/console"
	"github.com/cocoonstack/cocoon/hypervisor"
	"github.com/cocoonstack/cocoon/utils"
)

func (h Handler) Start(cmd *cobra.Command, args []string) error {
	ctx, conf := h.Init(cmd)
	ids, err := api.StartVMs(ctx, conf, args)
	return outputBatch(ctx, cmd, "start", "started", ids, err)
}

func (h Handler) Stop(cmd *cobra.Command, args []string) error {
	spec := stopSpecFromFlags(cmd)
	ctx, conf := h.Init(cmd)
	ids, err := api.StopVMs(ctx, conf, args, spec)
	return outputBatch(ctx, cmd, "stop", "stopped", ids, err)
}

func (h Handler) Inspect(cmd *cobra.Command, args []string) error {
	ctx, conf := h.Init(cmd)

	view, err := api.InspectVM(ctx, conf, args[0])
	if err != nil {
		return fmt.Errorf("inspect: %w", err)
	}
	return cliutil.OutputJSON(view)
}

func (h Handler) Console(cmd *cobra.Command, args []string) error {
	ctx, conf := h.Init(cmd)

	conn, err := api.OpenConsole(ctx, conf, args[0])
	if err != nil {
		return err
	}
	ref := args[0]
	defer conn.Close() //nolint:errcheck
	defer utils.CloseOnCancel(ctx, conn)()

	escapeStr := cliutil.FlagStr(cmd, "escape-char")
	escapeChar, err := console.ParseEscapeChar(escapeStr)
	if err != nil {
		return err
	}

	inFd := os.Stdin.Fd()
	if !term.IsTerminal(inFd) {
		return fmt.Errorf("stdin is not a terminal")
	}

	oldState, err := term.SetRawTerminal(inFd)
	if err != nil {
		return fmt.Errorf("set raw mode: %w", err)
	}
	defer func() {
		_ = term.RestoreTerminal(inFd, oldState)
		fmt.Fprintf(os.Stderr, "\r\nDisconnected from %s.\r\n", ref)
	}()

	escapeDisplay := console.FormatEscapeChar(escapeChar)
	fmt.Fprintf(os.Stderr, "Connected to %s (escape sequence: %s.)\r\n", ref, escapeDisplay)

	if f, ok := conn.(*os.File); ok {
		if rc, rcErr := f.SyscallConn(); rcErr == nil {
			var ptyFd uintptr
			_ = rc.Control(func(fd uintptr) { ptyFd = fd })
			defer console.HandleResize(inFd, ptyFd)()
		}
	}

	escapeKeys := []byte{escapeChar, '.'}
	if err := console.Relay(conn, escapeKeys); err != nil && ctx.Err() == nil {
		return fmt.Errorf("relay: %w", err)
	}
	return nil
}

func (h Handler) Logs(cmd *cobra.Command, args []string) error {
	ctx, conf := h.Init(cmd)
	path, err := api.VMLogPath(ctx, conf, args[0])
	if err != nil {
		return err
	}
	follow := cliutil.FlagBool(cmd, "follow")
	tail := cliutil.FlagInt(cmd, "tail")
	return streamLog(ctx, path, follow, tail)
}

func (h Handler) RM(cmd *cobra.Command, args []string) error {
	force := cliutil.FlagBool(cmd, "force")
	ctx, conf := h.Init(cmd)
	ids, err := api.DeleteVMs(ctx, conf, args, force)
	return outputBatch(ctx, cmd, "rm", "deleted", ids, err)
}

func stopSpecFromFlags(cmd *cobra.Command) hypervisor.StopSpec {
	return hypervisor.StopSpec{
		Force:   cliutil.FlagBool(cmd, "force"),
		Timeout: time.Duration(cliutil.FlagInt(cmd, "timeout")) * time.Second,
	}
}

// outputBatch prints nothing for nil ids: the refs did not reach a backend.
func outputBatch(ctx context.Context, cmd *cobra.Command, name, pastTense string, ids []string, err error) error {
	if ids == nil {
		return err
	}
	logger := log.WithFunc("cmd.vm." + name)
	for _, id := range ids {
		logger.Infof(ctx, "%s: %s", pastTense, id)
	}
	if cliutil.WantJSON(cmd) {
		return cmp.Or(cliutil.OutputJSON(map[string][]string{"succeeded": ids}), err)
	}
	if err != nil {
		return err
	}
	if len(ids) == 0 {
		logger.Infof(ctx, "no VMs %s", pastTense)
	}
	return nil
}
