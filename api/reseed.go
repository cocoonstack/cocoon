package api

import (
	"context"
	"crypto/rand"
	"fmt"
	"os"
	"os/exec"
	"syscall"
	"time"

	"github.com/projecteru2/core/log"

	"github.com/cocoonstack/cocoon-agent/client"
	"github.com/cocoonstack/cocoon/config"
	"github.com/cocoonstack/cocoon/hypervisor"
	"github.com/cocoonstack/cocoon/types"
)

const (
	reseedEntropyBytes  = 32
	reseedRetryDelay    = 2 * time.Second
	reseedDialTimeout   = time.Minute
	reseedTimeout       = 5 * time.Minute
	reseedInlineTimeout = 16 * time.Second
)

var (
	dialVsock    = DialHybridVsock
	startInScope = hypervisor.StartInScope
)

// ReseedVM redials until the agent accepts, then waits for its reply; each wait has its own limit.
func ReseedVM(ctx context.Context, vm *types.VM, regenMachineID bool) error {
	if vm.VsockSocket == "" {
		return fmt.Errorf("reseed: %w (recreate the VM to enable agent reseed)", ErrVsockNotConfigured)
	}
	entropy := make([]byte, reseedEntropyBytes)
	if _, err := rand.Read(entropy); err != nil {
		return fmt.Errorf("reseed: generate entropy: %w", err)
	}

	ctx, cancel := context.WithTimeout(ctx, reseedTimeout)
	defer cancel()
	dialCtx, cancelDial := context.WithTimeout(ctx, reseedDialTimeout)
	defer cancelDial()
	for {
		conn, err := dialVsock(dialCtx, vm.VsockSocket, hypervisor.VsockAgentPort)
		if err == nil {
			if err = client.Reseed(ctx, conn, entropy, regenMachineID); err != nil {
				return fmt.Errorf("reseed: %w", err)
			}
			return nil
		}
		select {
		case <-dialCtx.Done():
			return fmt.Errorf("reseed: dial agent: %w", err)
		case <-time.After(reseedRetryDelay):
		}
	}
}

// reseedAfterResume detaches by default: the post-resume vsock dial would otherwise sit on every clone/restore critical path.
func reseedAfterResume(ctx context.Context, conf *config.Config, hyper hypervisor.Hypervisor, vm *types.VM, regenMachineID bool) {
	if vm.VsockSocket == "" || vm.Config.Windows || !detachReseed(ctx, conf, hyper, vm, regenMachineID) {
		signalReseed(ctx, vm, regenMachineID)
	}
}

// detachReseed passes the resolved dirs and meta engine to the child, which has no config file.
func detachReseed(ctx context.Context, conf *config.Config, hyper hypervisor.Hypervisor, vm *types.VM, regenMachineID bool) bool {
	logger := log.WithFunc("api.detachReseed")
	args := []string{"--root-dir", conf.RootDir, "--run-dir", conf.RunDir, "--log-dir", conf.LogDir, "vm", "reseed"}
	if regenMachineID {
		args = append(args, "--machine-id")
	}
	c := exec.Command(hypervisor.SelfExe, append(args, vm.ID)...) //nolint:gosec // self re-exec, args are internal flags/IDs
	c.Env = append(os.Environ(), "COCOON_META_BACKEND="+ResolveMetaBackend(conf))
	c.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
	if logFile, openErr := openVMLog(ctx, hyper, vm.ID); openErr != nil {
		logger.Warnf(ctx, "open log of %s for detached reseed: %v", vm.ID, openErr)
	} else {
		defer logFile.Close() //nolint:errcheck
		c.Stderr = logFile
	}
	if err := startInScope(c, conf.CgroupParentDir(), vm.ID); err != nil {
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
	logger := log.WithFunc("api.signalReseed")
	if vm.Config.Windows {
		logger.Debug(ctx, "skip reseed signal: Windows guest")
		return false
	}
	if vm.VsockSocket == "" {
		logger.Warnf(ctx, "skip reseed for %s: no vsock; this clone keeps the snapshot's CRNG state — recreate the VM to enable the agent", vm.ID)
		return false
	}
	ctx, cancel := context.WithTimeout(ctx, reseedInlineTimeout)
	defer cancel()
	if err := ReseedVM(ctx, vm, regenMachineID); err != nil {
		logger.Warnf(ctx, "reseed signal failed (agent >= v0.1.6 required): %v; run 'cocoon vm reseed %s' after fixing", err, vm.ID)
	}
	return true
}
