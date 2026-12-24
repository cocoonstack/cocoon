package hypervisor

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"net"
	"os"
	"path/filepath"
	"slices"
	"syscall"
	"time"

	"github.com/projecteru2/core/log"

	"github.com/cocoonstack/cocoon/metering"
	"github.com/cocoonstack/cocoon/types"
	"github.com/cocoonstack/cocoon/utils"
)

const (
	socketProbeTimeout = 500 * time.Millisecond

	// persistTimeout bounds uncancelable bookkeeping writes (quarantine, rollback): losing them to Ctrl-C leaves half-cleaned state authoritative.
	persistTimeout = time.Minute
)

// WithRunningVM calls fn if rec still points to a live VM process.
func (b *Backend) WithRunningVM(ctx context.Context, rec *VMRecord, fn PIDHook) error {
	return b.withRunningVM(ctx, rec, nil, fn)
}

// ReconcileToRunning returns the committed generation (zero if unchanged) and emits a fresh compute.start when no interval is open.
func (b *Backend) ReconcileToRunning(ctx context.Context, id string) (uint64, error) {
	now := timeNow()
	var gen uint64
	if err := b.updateVM(ctx, id, func(r *VMRecord) ([]metering.Entry, bool) {
		gen = 0
		if r.State == types.VMStateRunning || r.State == types.VMStateCreating || r.Quarantine != "" {
			return nil, false
		}
		if _, statErr := os.Stat(filepath.Join(r.RunDir, restoreDirtyName)); statErr == nil {
			return nil, false
		}
		emitReason, transition := bootReasons(r.FirstBooted)
		open := hasOpenComputeInterval(r)
		markTransition(r, types.VMStateRunning, transition, now)
		r.StoppedAt = nil
		r.QuiescePending = false
		gen = r.TransitionGeneration
		if open {
			return nil, true
		}
		r.StartedAt = &now
		r.FirstBooted = true
		return []metering.Entry{b.makeEntry(metering.KindVMComputeStart, id, emitReason, shapeFromConfig(r.Config), now)}, true
	}); err != nil {
		log.WithFunc(b.Typ+".ReconcileToRunning").Warnf(ctx, "flip %s to running: %v", id, err)
		return 0, err
	}
	return gen, nil
}

// isAPISocketLive dials the record's API socket: ENOENT and ECONNREFUSED are a clean false, any other dial error returns fail-closed.
func (b *Backend) isAPISocketLive(ctx context.Context, rec *VMRecord) (bool, error) {
	sock := SocketPath(rec.RunDir)
	dialCtx, cancel := context.WithTimeout(ctx, socketProbeTimeout)
	defer cancel()
	conn, err := (&net.Dialer{}).DialContext(dialCtx, "unix", sock)
	if err == nil {
		_ = conn.Close()
		return true, nil
	}
	if errors.Is(err, fs.ErrNotExist) || errors.Is(err, syscall.ECONNREFUSED) {
		return false, nil
	}
	return true, err
}

// updateState flips id to Stopped or Error; Stopped closes an open compute interval.
func (b *Backend) updateState(ctx context.Context, id string, state types.VMState) error {
	now := timeNow()
	return b.updateVM(ctx, id, func(r *VMRecord) ([]metering.Entry, bool) {
		if state != types.VMStateStopped {
			markTransition(r, state, types.TransitionError, now)
			return nil, true
		}
		open := hasOpenComputeInterval(r)
		wasUp := open || r.State == types.VMStateRunning
		markTransition(r, state, types.TransitionStopUser, now)
		r.QuiescePending = needsQuiesce(r)
		if wasUp {
			// A VM that was up gets a stop time even when its ledger interval was never opened.
			r.StoppedAt = &now
		}
		if !open {
			return nil, true
		}
		return []metering.Entry{b.makeEntry(metering.KindVMComputeStop, id, metering.ReasonStopUser, shapeFromConfig(r.Config), now)}, true
	})
}

func (b *Backend) markError(ctx context.Context, id string) {
	ctx, cancel := detachedWrite(ctx)
	defer cancel()
	if err := b.updateState(ctx, id, types.VMStateError); err != nil {
		log.WithFunc(b.Typ+".markError").Errorf(ctx, err, "mark VM %s error", id)
	}
}

// quarantineVM marks the VM error and persists the quarantine reason (see VMRecord.Quarantine).
func (b *Backend) quarantineVM(ctx context.Context, id, reason string) {
	ctx, cancel := detachedWrite(ctx)
	defer cancel()
	now := timeNow()
	if err := b.updateVM(ctx, id, func(r *VMRecord) ([]metering.Entry, bool) {
		markTransition(r, types.VMStateError, types.TransitionError, now)
		r.Quarantine = reason
		return nil, true
	}); err != nil {
		log.WithFunc(b.Typ+".quarantineVM").Errorf(ctx, err, "quarantine VM %s", id)
	}
}

// markStarted flips id to VMStateRunning; a VM with an open compute interval is stale-running (close stop-crash, then open fresh).
func (b *Backend) markStarted(ctx context.Context, id string) error {
	ctx, cancel := detachedWrite(ctx)
	defer cancel()
	now := timeNow()
	return b.updateVM(ctx, id, func(r *VMRecord) ([]metering.Entry, bool) {
		shape := shapeFromConfig(r.Config)
		emitReason, transition := bootReasons(r.FirstBooted)
		var staged []metering.Entry
		if hasOpenComputeInterval(r) {
			staged = append(staged, b.makeEntry(metering.KindVMComputeStop, id, metering.ReasonStopCrash, shape, now))
		}
		staged = append(staged, b.makeEntry(metering.KindVMComputeStart, id, emitReason, shape, now))
		markTransition(r, types.VMStateRunning, transition, now)
		r.StartedAt = &now
		r.StoppedAt = nil
		r.FirstBooted = true
		r.QuiescePending = false
		return staged, true
	})
}

// withRunningVM resolves liveness against the caller's /proc walk; a nil scan walks now, so batch callers turn N walks into one.
func (b *Backend) withRunningVM(ctx context.Context, rec *VMRecord, scan *utils.ProcScan, fn PIDHook) error {
	logger := log.WithFunc(b.Typ + ".withRunningVM")
	pid, pidErr := utils.ReadPIDFile(b.PIDFilePath(rec.RunDir))
	if pidErr != nil && !errors.Is(pidErr, fs.ErrNotExist) {
		logger.Warnf(ctx, "read PID file: %v", pidErr)
	}
	sockPath := SocketPath(rec.RunDir)
	if utils.VerifyProcessCmdline(pid, sockPath) {
		return fn(pid)
	}
	// Fail closed: an inconclusive scan must not read as ErrNotRunning.
	scanned, scanErr := b.scanFor(scan, sockPath)
	if scanErr != nil {
		return fmt.Errorf("vm %s: pidfile-based check failed and /proc scan errored: %w (resolve the host issue and retry)", rec.ID, scanErr)
	}
	if len(scanned) == 0 {
		return ErrNotRunning
	}
	logger.Warnf(ctx, "VM %s recovered live pids %v via cmdline scan", rec.ID, scanned)
	return fn(scanned[0])
}

func (b *Backend) scanFor(scan *utils.ProcScan, sockPath string) ([]int, error) {
	if scan != nil {
		return slices.DeleteFunc(scan.Find(sockPath), func(pid int) bool {
			return !utils.VerifyProcessCmdline(pid, sockPath)
		}), nil
	}
	return utils.FindVMMByCmdline(b.Conf.BinaryName(), sockPath)
}

// Metering entries stage inside the closure and publish only after commit, so a retried closure cannot double-emit.
func (b *Backend) updateVM(ctx context.Context, id string, mutate func(r *VMRecord) (emits []metering.Entry, write bool)) error {
	var emits []metering.Entry
	if err := b.update(ctx, func(t *vmTx) error {
		emits = nil
		r, err := t.Get(id)
		if err != nil || r == nil {
			return err
		}
		var write bool
		if emits, write = mutate(r); !write {
			return nil
		}
		return t.Put(id, r)
	}); err != nil {
		return err
	}
	for _, e := range emits {
		b.Metering.Emit(ctx, e)
	}
	return nil
}

// markFailedOperation schedules network convergence after an operation may have left plumbing up without a usable VMM.
func (b *Backend) markFailedOperation(ctx context.Context, id string, markError bool) {
	ctx, cancel := detachedWrite(ctx)
	defer cancel()
	now := timeNow()
	if err := b.updateVM(ctx, id, func(r *VMRecord) ([]metering.Entry, bool) {
		if markError && r.State != types.VMStateError {
			markTransition(r, types.VMStateError, types.TransitionError, now)
		}
		r.CPUSet, r.QueueCPUs = "", ""
		r.QuiescePending = needsQuiesce(r)
		return nil, true
	}); err != nil {
		log.WithFunc(b.Typ+".markFailedOperation").Errorf(ctx, err, "persist failed operation for VM %s", id)
	}
}

func detachedWrite(ctx context.Context) (context.Context, context.CancelFunc) {
	return context.WithTimeout(context.WithoutCancel(ctx), persistTimeout)
}

// hasOpenComputeInterval reports an unmatched compute.start.
func hasOpenComputeInterval(r *VMRecord) bool {
	return r != nil && r.StartedAt != nil && r.StoppedAt == nil
}

// markTransition stamps one committed state change and bumps the generation.
func markTransition(r *VMRecord, state types.VMState, reason types.TransitionReason, at time.Time) {
	r.State = state
	r.TransitionGeneration++
	r.LastTransitionReason = reason
	r.LastTransitionAt = &at
	r.UpdatedAt = at
	// A recorded placement means the VMM may hold those cpus; only Stopped proves it is gone, an Error-state VMM may still be pinned.
	if state == types.VMStateStopped {
		r.CPUSet, r.QueueCPUs = "", ""
	}
}

// needsQuiesce reports whether the VM owns host plumbing a stop must bring down.
func needsQuiesce(r *VMRecord) bool {
	return r != nil && len(r.NetworkConfigs) > 0
}

func bootReasons(firstBooted bool) (metering.Reason, types.TransitionReason) {
	if firstBooted {
		return metering.ReasonRestart, types.TransitionRestart
	}
	return metering.ReasonBoot, types.TransitionBoot
}
