package vm

import (
	"context"
	"crypto/rand"
	"fmt"
	"os"
	"os/exec"
	"syscall"
	"time"

	"github.com/projecteru2/core/log"
	"github.com/spf13/cobra"

	"github.com/cocoonstack/cocoon-agent/client"
	"github.com/cocoonstack/cocoon/cmd/cliutil"
	cmdcore "github.com/cocoonstack/cocoon/cmd/core"
	"github.com/cocoonstack/cocoon/config"
	"github.com/cocoonstack/cocoon/hypervisor"
	"github.com/cocoonstack/cocoon/types"
)

const (
	reseedEntropyBytes   = 32
	reseedMaxAttempts    = 3
	reseedRetryDelay     = 2 * time.Second
	reseedAttemptTimeout = 4 * time.Second
)

func (h Handler) Reseed(cmd *cobra.Command, args []string) error {
	ctx, conf := h.Init(cmd)
	ref := args[0]
	regenMachineID := cliutil.FlagBool(cmd, "machine-id")

	vm, err := h.resolveRunningVM(ctx, conf, "reseed", ref)
	if err != nil {
		return err
	}
	return reseedVM(ctx, vm, regenMachineID)
}

// reseedAfterResume detaches by default: the post-resume vsock dial would otherwise sit on every clone/restore critical path.
func (h Handler) reseedAfterResume(ctx context.Context, conf *config.Config, hyper hypervisor.Hypervisor, vm *types.VM, regenMachineID bool) {
	if vm.VsockSocket == "" || vm.Config.Windows || !detachReseed(ctx, conf, hyper, vm, regenMachineID) {
		signalReseed(ctx, vm, regenMachineID)
	}
}

// reseedVM retries only a failed dial: the agent re-listens shortly after resume.
func reseedVM(ctx context.Context, vm *types.VM, regenMachineID bool) error {
	if vm.VsockSocket == "" {
		return fmt.Errorf("reseed: %w (recreate the VM to enable agent reseed)", errVsockNotConfigured)
	}
	entropy := make([]byte, reseedEntropyBytes)
	if _, err := rand.Read(entropy); err != nil {
		return fmt.Errorf("reseed: generate entropy: %w", err)
	}

	var dialErr error
	for attempt := 1; attempt <= reseedMaxAttempts; attempt++ {
		if err := ctx.Err(); err != nil {
			return err
		}
		attemptCtx, cancel := context.WithTimeout(ctx, reseedAttemptTimeout)
		conn, err := dialHybridVsock(attemptCtx, vm.VsockSocket, hypervisor.VsockAgentPort)
		if err != nil {
			cancel()
			dialErr = err
			if attempt < reseedMaxAttempts {
				select {
				case <-ctx.Done():
					return ctx.Err()
				case <-time.After(reseedRetryDelay):
				}
			}
			continue
		}
		err = client.Reseed(attemptCtx, conn, entropy, regenMachineID)
		conn.Close() //nolint:errcheck,gosec
		cancel()
		if err != nil {
			return fmt.Errorf("reseed: %w", err)
		}
		return nil
	}
	return fmt.Errorf("reseed: dial agent: %w", dialErr)
}

// detachReseed passes the resolved dirs and meta engine to the child, which has no config file.
func detachReseed(ctx context.Context, conf *config.Config, hyper hypervisor.Hypervisor, vm *types.VM, regenMachineID bool) bool {
	logger := log.WithFunc("cmd.vm.detachReseed")
	exe, err := os.Executable()
	if err != nil {
		return false
	}
	args := []string{"--root-dir", conf.RootDir, "--run-dir", conf.RunDir, "--log-dir", conf.LogDir, "vm", "reseed"}
	if regenMachineID {
		args = append(args, "--machine-id")
	}
	c := exec.Command(exe, append(args, vm.ID)...) //nolint:gosec // self re-exec: path from os.Executable, args are internal flags/IDs
	c.Env = append(os.Environ(), "COCOON_META_BACKEND="+cmdcore.ResolveMetaBackend(conf))
	c.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
	if logFile, openErr := openVMLog(ctx, hyper, vm.ID); openErr != nil {
		logger.Warnf(ctx, "open log of %s for detached reseed: %v", vm.ID, openErr)
	} else {
		defer logFile.Close() //nolint:errcheck
		c.Stderr = logFile
	}
	if err := c.Start(); err != nil {
		logger.Warnf(ctx, "detached reseed spawn failed, reseeding inline: %v", err)
		return false
	}
	go c.Wait() //nolint:errcheck
	return true
}

func openVMLog(ctx context.Context, hyper hypervisor.Hypervisor, vmID string) (*os.File, error) {
	path, err := hyper.LogPath(ctx, vmID)
	if err != nil {
		return nil, err
	}
	return os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_APPEND, 0o600) //nolint:gosec
}

func signalReseed(ctx context.Context, vm *types.VM, regenMachineID bool) bool {
	logger := log.WithFunc("cmd.vm.signalReseed")
	if vm.Config.Windows {
		logger.Debug(ctx, "skip reseed signal: Windows guest")
		return false
	}
	if vm.VsockSocket == "" {
		logger.Warnf(ctx, "skip reseed for %s: no vsock; this clone keeps the snapshot's CRNG state — recreate the VM to enable the agent", vm.ID)
		return false
	}
	if err := reseedVM(ctx, vm, regenMachineID); err != nil {
		logger.Warnf(ctx, "reseed signal failed (agent >= v0.1.6 required): %v; run 'cocoon vm reseed %s' after fixing", err, vm.ID)
	}
	return true
}

func refreshVM(ctx context.Context, hyper hypervisor.Hypervisor, vm *types.VM) *types.VM {
	info, err := hyper.Inspect(ctx, vm.ID)
	if err != nil {
		log.WithFunc("cmd.vm.refreshVM").Warnf(ctx, "refresh VM %s: %v (output may be stale)", vm.ID, err)
		return vm
	}
	return info
}
