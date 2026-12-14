package hypervisor

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"

	"github.com/projecteru2/core/log"
	"golang.org/x/sys/unix"

	"github.com/cocoonstack/cocoon/cgroup"
	"github.com/cocoonstack/cocoon/types"
	"github.com/cocoonstack/cocoon/utils"
)

// StartAll runs startOne per ref over one /proc scan; each start flips its own state under its VM's ops lock.
func (b *Backend) StartAll(ctx context.Context, refs []string, startOne StartOp) ([]string, error) {
	ids, err := b.resolveRefs(ctx, refs)
	if err != nil {
		return nil, err
	}
	procScan, err := utils.ScanProcsByBinary(b.Conf.BinaryName())
	if err != nil {
		return nil, fmt.Errorf("refuse start: /proc scan errored: %w (resolve the host issue and retry)", err)
	}
	return b.forEachVM(ctx, ids, "Start", func(ctx context.Context, id string) error {
		return startOne(ctx, id, &procScan)
	})
}

// StartSequence flips Running inside the ops lock, so a stop queued behind this start cannot be overwritten by a late state write.
func (b *Backend) StartSequence(ctx context.Context, id string, scan *utils.ProcScan, spec StartSpec) error {
	unlock, err := b.LockVMOps(ctx, id)
	if err != nil {
		return err
	}
	defer unlock()
	rec, err := b.prepareStart(ctx, id, scan, spec)
	if err != nil {
		return err
	}
	if rec == nil {
		return nil
	}
	// Inside the ops lock so a concurrent stop's late quiesce cannot bring this VM's plumbing down after it is up.
	if err = b.recoverNetwork(ctx, rec); err != nil {
		b.markFailedOperation(ctx, id, true)
		return fmt.Errorf("recover network: %w", err)
	}
	sockPath := SocketPath(rec.RunDir)
	pid, err := spec.Launch(ctx, rec, sockPath)
	if err != nil {
		b.markFailedOperation(ctx, id, true)
		return fmt.Errorf("launch VM: %w", err)
	}
	if spec.PostLaunch != nil {
		if err := spec.PostLaunch(ctx, rec, sockPath, pid); err != nil {
			b.AbortLaunch(ctx, pid, sockPath, rec.RunDir)
			b.markFailedOperation(ctx, id, true)
			return fmt.Errorf("configure VM: %w", err)
		}
	}
	if err := b.markStarted(ctx, id); err != nil {
		return fmt.Errorf("vm %s is up but its record is not: rerun vm start: %w", id, err)
	}
	return nil
}

// LaunchVMProcess starts spec.Cmd and waits for the API socket; exited closes when the VMM is reaped.
func (b *Backend) LaunchVMProcess(ctx context.Context, spec LaunchSpec) (pid int, exited <-chan struct{}, err error) {
	reaped := make(chan struct{})
	started := false
	binaryName := b.Conf.BinaryName()
	pidPath := b.PIDFilePath(spec.Rec.RunDir)
	sockPath := SocketPath(spec.Rec.RunDir)
	defer func() {
		if err == nil {
			return
		}
		if started {
			_ = spec.Cmd.Process.Kill()
			<-reaped
			_ = os.Remove(pidPath)
		}
	}()

	knobs := cgroup.ResolveKnobs(&spec.Rec.Config.Config)
	knobs.CPUSet = spec.Rec.CPUSet
	scope, err := cgroup.Prepare(ctx, b.Conf.CgroupParentDir(), b.Conf.CgroupCPUFence(), spec.Rec.ID, knobs, spec.DeferCPUQuota)
	if err != nil {
		return 0, nil, fmt.Errorf("prepare cgroup scope: %w", err)
	}
	defer scope.Close() //nolint:errcheck
	setCmdCgroupFD(spec.Cmd, scope)

	if spec.NetnsPath != "" {
		restore, nsErr := enterNetns(spec.NetnsPath)
		if nsErr != nil {
			return 0, nil, fmt.Errorf("enter netns: %w", nsErr)
		}
		defer restore()
	}

	raiseVMMRlimits(ctx)
	if err = spec.Cmd.Start(); err != nil {
		return 0, nil, fmt.Errorf("exec %s: %w", binaryName, err)
	}
	started = true
	// Reap before the socket wait: an unreaped zombie answers kill(0), so a VMM that died on bad args would wait out the full timeout.
	go func() {
		_ = spec.Cmd.Wait()
		close(reaped)
	}()
	pid = spec.Cmd.Process.Pid

	if err = utils.WritePIDFile(pidPath, pid); err != nil {
		return 0, nil, fmt.Errorf("write PID file: %w", err)
	}

	if err = WaitForSocket(ctx, sockPath, pid, b.Conf.SocketWaitTimeout(), binaryName); err != nil {
		return 0, nil, err
	}
	return pid, reaped, nil
}

// ArmCPUQuota sets the finite quota on a scope launched with DeferCPUQuota; call after memory load, before resume.
func (b *Backend) ArmCPUQuota(id string, cfg *types.Config) error {
	if err := cgroup.Arm(b.Conf.CgroupParentDir(), id, cgroup.ResolveKnobs(cfg)); err != nil {
		return fmt.Errorf("arm cpu quota: %w", err)
	}
	return nil
}

func (b *Backend) AbortLaunch(ctx context.Context, pid int, sockPath, runDir string) {
	_ = utils.TerminateProcess(ctx, pid, sockPath, b.Conf.TerminateGracePeriod())
	CleanupRuntimeFiles(ctx, runDir, b.RuntimeFiles)
}

func (b *Backend) prepareStart(ctx context.Context, id string, scan *utils.ProcScan, spec StartSpec) (*VMRecord, error) {
	rec, err := b.entryGuardLoad(ctx, id)
	if err != nil {
		return nil, err
	}
	if rec.Quarantine != "" {
		return nil, utils.WithKind(ErrStateConflict, fmt.Errorf("vm %s is quarantined (%s); recover with vm restore or delete with vm rm", id, rec.Quarantine))
	}
	if rec.State == types.VMStateCreating {
		return nil, utils.WithKind(ErrStateConflict, fmt.Errorf("vm %s is still being created", id))
	}
	// Tombstone survives lost quarantine writes and process death mid-restore; the mixed run dir must not boot.
	markerPath := filepath.Join(rec.RunDir, restoreDirtyName)
	switch marker, statErr := os.Stat(markerPath); {
	case statErr == nil && rec.StartedAt != nil && marker.ModTime().Before(*rec.StartedAt):
		if err = os.Remove(markerPath); err != nil && !errors.Is(err, fs.ErrNotExist) {
			return nil, fmt.Errorf("clear stale restore tombstone for %s: %w", id, err)
		}
	case statErr == nil:
		return nil, utils.WithKind(ErrStateConflict, fmt.Errorf("vm %s has an interrupted restore; recover with vm restore or delete with vm rm", id))
	case !errors.Is(statErr, fs.ErrNotExist):
		return nil, fmt.Errorf("check restore tombstone for %s: %w", id, statErr)
	}

	runErr := b.withRunningVM(ctx, &rec, scan, func(pid int) error {
		if convergeErr := spec.ConvergeRunning(ctx, &rec, SocketPath(rec.RunDir), pid); convergeErr != nil {
			return convergeErr
		}
		if rec.State == types.VMStateRunning {
			return nil
		}
		_, reconcileErr := b.ReconcileToRunning(ctx, id)
		return reconcileErr
	})
	switch {
	case runErr == nil:
		return nil, nil
	case errors.Is(runErr, ErrNotRunning):
		b.convergeCrashedStart(ctx, &rec)
		if err = RefuseFinalSeries(rec.RunDir); err != nil {
			return nil, err
		}
	default:
		return nil, fmt.Errorf("reconcile running VM %s: %w", id, runErr)
	}

	if err = utils.EnsureDirs(rec.RunDir, rec.LogDir); err != nil {
		return nil, fmt.Errorf("ensure dirs: %w", err)
	}
	CleanupRuntimeFiles(ctx, rec.RunDir, b.RuntimeFiles)
	if err = validateRecordInvariants(&rec); err != nil {
		b.markError(ctx, id)
		return nil, err
	}
	placed, err := b.placeRecord(ctx, id, &rec.Config.Config)
	if err != nil {
		return nil, fmt.Errorf("place VM: %w", err)
	}
	return &placed, nil
}

func raiseVMMRlimits(ctx context.Context) {
	logger := log.WithFunc("hypervisor.raiseVMMRlimits")
	inf := unix.Rlimit{Cur: unix.RLIM_INFINITY, Max: unix.RLIM_INFINITY}
	if err := unix.Setrlimit(unix.RLIMIT_MEMLOCK, &inf); err != nil {
		logger.Warnf(ctx, "raise RLIMIT_MEMLOCK: %v", err)
	}
	var nofile unix.Rlimit
	if err := unix.Getrlimit(unix.RLIMIT_NOFILE, &nofile); err == nil && nofile.Cur < nofile.Max {
		nofile.Cur = nofile.Max
		if err := unix.Setrlimit(unix.RLIMIT_NOFILE, &nofile); err != nil {
			logger.Warnf(ctx, "raise RLIMIT_NOFILE: %v", err)
		}
	}
}
