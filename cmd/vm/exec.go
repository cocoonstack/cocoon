package vm

import (
	"fmt"
	"io"
	"os"
	"strings"

	"github.com/spf13/cobra"

	"github.com/cocoonstack/cocoon-agent/client"
	"github.com/cocoonstack/cocoon/cmd/cliutil"
	cmdcore "github.com/cocoonstack/cocoon/cmd/core"
	"github.com/cocoonstack/cocoon/hypervisor"
)

// ExecExitError carries the agent child's exit code for host-shell propagation.
type ExecExitError struct{ Code int }

func (e *ExecExitError) Error() string { return fmt.Sprintf("exit code %d", e.Code) }

func (h Handler) Exec(cmd *cobra.Command, args []string) error {
	ctx, conf := h.Init(cmd)
	ref, argv := args[0], args[1:]

	info, err := h.resolveRunningVM(ctx, conf, "exec", ref)
	if err != nil {
		return err
	}
	if info.VsockSocket == "" {
		return fmt.Errorf("exec: %w (recreate the VM to enable agent exec)", cmdcore.ErrVsockNotConfigured)
	}

	envPairs := cliutil.FlagStrings(cmd, "env")
	env, err := parseExecEnv(envPairs)
	if err != nil {
		return err
	}

	conn, err := cmdcore.DialHybridVsock(ctx, info.VsockSocket, hypervisor.VsockAgentPort)
	if err != nil {
		return fmt.Errorf("exec: dial agent: %w (cocoon-agent may still be starting; retry shortly)", err)
	}
	defer conn.Close() //nolint:errcheck

	// Stdin is opt-in: a nil reader keeps the pump from swallowing a scripted caller's remaining script.
	var stdin io.Reader
	if cliutil.FlagBool(cmd, "interactive") {
		stdin = os.Stdin
	}
	code, err := client.Run(ctx, conn, argv, env, stdin, os.Stdout, os.Stderr)
	if err != nil {
		return fmt.Errorf("exec: %w", err)
	}
	if code != 0 {
		// Suppress cobra's "Error: exit code N" so callers (e.g. vk-cocoon) only see the child's own output + exit code.
		cmd.SilenceErrors = true
		return &ExecExitError{Code: code}
	}
	return nil
}

func parseExecEnv(pairs []string) (map[string]string, error) {
	out := make(map[string]string, len(pairs))
	for _, p := range pairs {
		k, v, ok := strings.Cut(p, "=")
		if !ok || k == "" {
			return nil, fmt.Errorf("--env %q must be KEY=VALUE", p)
		}
		out[k] = v
	}
	return out, nil
}
