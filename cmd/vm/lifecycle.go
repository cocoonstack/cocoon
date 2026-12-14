package vm

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"os"
	"time"

	"github.com/moby/term"
	"github.com/projecteru2/core/log"
	"github.com/spf13/cobra"

	"github.com/cocoonstack/cocoon/cmd/cliutil"
	cmdcore "github.com/cocoonstack/cocoon/cmd/core"
	"github.com/cocoonstack/cocoon/console"
	"github.com/cocoonstack/cocoon/hypervisor"
)

type batchOp func(context.Context, hypervisor.Hypervisor, []string) ([]string, error)

func (h Handler) Start(cmd *cobra.Command, args []string) error {
	return h.runRouted(cmd, args, "start", "started", func(ctx context.Context, hyper hypervisor.Hypervisor, refs []string) ([]string, error) {
		return hyper.Start(ctx, refs)
	})
}

func (h Handler) Stop(cmd *cobra.Command, args []string) error {
	spec := stopSpecFromFlags(cmd)
	return h.runRouted(cmd, args, "stop", "stopped", func(ctx context.Context, hyper hypervisor.Hypervisor, refs []string) ([]string, error) {
		return hyper.Stop(ctx, refs, spec)
	})
}

func (h Handler) Inspect(cmd *cobra.Command, args []string) error {
	ctx, conf := h.Init(cmd)

	view, err := cmdcore.InspectVM(ctx, conf, args[0])
	if err != nil {
		return fmt.Errorf("inspect: %w", err)
	}
	return cliutil.OutputJSON(view)
}

func (h Handler) Console(cmd *cobra.Command, args []string) error {
	ctx, conf := h.Init(cmd)

	hyper, _, err := cmdcore.FindVM(ctx, conf, args[0])
	if err != nil {
		return fmt.Errorf("console: %w", err)
	}
	ref := args[0]

	conn, err := hyper.Console(ctx, ref)
	if err != nil {
		return fmt.Errorf("console: %w", err)
	}
	defer conn.Close() //nolint:errcheck
	defer cmdcore.CloseOnCancel(ctx, conn)()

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
	hyper, _, err := cmdcore.FindVM(ctx, conf, args[0])
	if err != nil {
		return fmt.Errorf("logs: %w", err)
	}
	path, err := hyper.LogPath(ctx, args[0])
	if err != nil {
		return fmt.Errorf("logs: %w", err)
	}
	follow := cliutil.FlagBool(cmd, "follow")
	tail := cliutil.FlagInt(cmd, "tail")
	return streamLog(ctx, path, follow, tail)
}

func (h Handler) RM(cmd *cobra.Command, args []string) error {
	force := cliutil.FlagBool(cmd, "force")
	return h.runRouted(cmd, args, "rm", "deleted", func(ctx context.Context, hyper hypervisor.Hypervisor, refs []string) ([]string, error) {
		return hyper.Delete(ctx, refs, force)
	})
}

func (h Handler) runRouted(cmd *cobra.Command, args []string, name, pastTense string, fn batchOp) error {
	ctx, conf := h.Init(cmd)
	hypers, err := cmdcore.InitAllHypervisors(ctx, conf)
	if err != nil {
		return err
	}
	routed, err := cmdcore.RouteRefs(ctx, hypers, args)
	if err != nil {
		return err
	}
	return batchRoutedCmd(ctx, cmd, name, pastTense, routed, fn)
}

func stopSpecFromFlags(cmd *cobra.Command) hypervisor.StopSpec {
	return hypervisor.StopSpec{
		Force:   cliutil.FlagBool(cmd, "force"),
		Timeout: time.Duration(cliutil.FlagInt(cmd, "timeout")) * time.Second,
	}
}

func batchRoutedCmd(ctx context.Context, cmd *cobra.Command, name, pastTense string, routed map[hypervisor.Hypervisor][]string, fn batchOp) error {
	logger := log.WithFunc("cmd.vm." + name)
	var allDone []string
	var errs []error
	for hyper, refs := range routed {
		done, err := fn(ctx, hyper, refs)
		for _, id := range done {
			logger.Infof(ctx, "%s: %s", pastTense, id)
		}
		allDone = append(allDone, done...)
		errs = append(errs, err)
	}
	err := errors.Join(errs...)
	if err != nil {
		err = fmt.Errorf("%s: %w", name, err)
	}
	if cliutil.WantJSON(cmd) {
		return cmp.Or(cliutil.OutputJSON(map[string][]string{"succeeded": allDone}), err)
	}
	if err != nil {
		return err
	}
	if len(allDone) == 0 {
		logger.Infof(ctx, "no VMs %s", pastTense)
	}
	return nil
}
