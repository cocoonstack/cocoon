package hypervisor

import (
	"context"
	"errors"
	"io/fs"
	"net"
	"net/http"
	"os"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/cocoonstack/cocoon/metering"
	meteringcapture "github.com/cocoonstack/cocoon/metering/capture"
	"github.com/cocoonstack/cocoon/types"
	"github.com/cocoonstack/cocoon/utils"
)

func TestDeleteAllStoppedVM(t *testing.T) {
	b, rec := newMeteringTestBackend(t)
	ctx := t.Context()
	const id = "vm-del"
	seedVMRecord(t, b, id, 2, 1<<30, 10<<30, true)
	runDir, logDir := shortTempDir(t), shortTempDir(t)
	if err := b.UpdateRecord(ctx, id, func(r *VMRecord) error {
		r.State = types.VMStateStopped
		r.RunDir = runDir
		r.LogDir = logDir
		return nil
	}); err != nil {
		t.Fatalf("seed dirs: %v", err)
	}

	deleted, err := b.DeleteAll(ctx, []string{id}, false, func(context.Context, string) error {
		t.Error("stopLocked must not run for a stopped VM")
		return nil
	})
	if err != nil {
		t.Fatalf("DeleteAll: %v", err)
	}
	if len(deleted) != 1 || deleted[0] != id {
		t.Fatalf("deleted = %v, want [%s]", deleted, id)
	}
	if err := b.stopOneSequence(ctx, id, nil); !errors.Is(err, ErrNotFound) || !strings.Contains(err.Error(), "vm not found") {
		t.Errorf("stop that waited out the delete = %v, want ErrNotFound and its text", err)
	}
	for _, dir := range []string{runDir, logDir} {
		if _, statErr := os.Stat(dir); !errors.Is(statErr, fs.ErrNotExist) {
			t.Errorf("dir %s should be removed, stat err: %v", dir, statErr)
		}
	}
	entries := rec.Entries()
	if len(entries) != 1 || entries[0].Kind != metering.KindVMStorageStop {
		t.Fatalf("got %+v, want one storage.stop (no open compute interval)", entries)
	}
}

func TestStopAfterUnexpectedExitIsIdempotent(t *testing.T) {
	b, _ := newMeteringTestBackend(t)
	ctx := t.Context()
	const id = "vm-stop-race"
	seedStoppedVMWithDirs(t, b, id)
	if err := b.UpdateRecord(ctx, id, func(r *VMRecord) error {
		r.TransitionGeneration = 7
		r.LastTransitionReason = types.TransitionUnexpectedExit
		r.QuiescePending = true
		r.NetSetup = types.NetSetup{
			NetBackend:     types.BackendCNI,
			NetworkConfigs: []*types.NetworkConfig{{}},
		}
		return nil
	}); err != nil {
		t.Fatalf("seed unexpected exit: %v", err)
	}
	quiesced := countQuiesces(b)

	if err := b.StopOneLocked(ctx, id, nil); err != nil {
		t.Fatalf("StopOneLocked: %v", err)
	}
	rec := recordOf(t, b, id)
	if rec.TransitionGeneration != 7 || rec.LastTransitionReason != types.TransitionUnexpectedExit {
		t.Fatalf("generation = %d, reason = %s; want 7/unexpected-exit", rec.TransitionGeneration, rec.LastTransitionReason)
	}
	if *quiesced != 1 || rec.QuiescePending {
		t.Fatalf("quiesced = %d, pending = %v; want 1/false", *quiesced, rec.QuiescePending)
	}
}

func TestStopRefusesACreatingPlaceholder(t *testing.T) {
	b, _ := newMeteringTestBackend(t)
	ctx := t.Context()
	const id = "vm-creating"
	seedVMRecord(t, b, id, 1, 1<<30, 10<<30, false)
	setVMState(t, b, id, types.VMStateCreating)

	err := b.StopOneLocked(ctx, id, nil)
	if !errors.Is(err, ErrStateConflict) || !strings.Contains(err.Error(), "still being created") {
		t.Fatalf("StopOneLocked: %v, want a still-being-created refusal", err)
	}
	if rec := recordOf(t, b, id); rec.State != types.VMStateCreating {
		t.Fatalf("state = %s, want creating left for the stale-create reclaim", rec.State)
	}
}

func TestDeleteForceTerminatesACreatingOrphan(t *testing.T) {
	b, id := newHibernateTestVM(t)
	ctx := t.Context()
	setVMState(t, b, id, types.VMStateCreating)
	rec := recordOf(t, b, id)
	pid, err := utils.ReadPIDFile(b.PIDFilePath(rec.RunDir))
	if err != nil {
		t.Fatalf("read stub pid: %v", err)
	}
	sock := SocketPath(rec.RunDir)
	if err := os.Remove(sock); err != nil {
		t.Fatalf("drop placeholder sock: %v", err)
	}
	ln, err := net.Listen("unix", sock)
	if err != nil {
		t.Fatalf("listen: %v", err)
	}
	ln.(*net.UnixListener).SetUnlinkOnClose(false)
	if err := ln.Close(); err != nil {
		t.Fatalf("close listener: %v", err)
	}
	b.RuntimeFiles = []string{APISocketName}
	stopLocked := stopLockedWith(b, nil)

	deleted, err := b.DeleteAll(ctx, []string{id}, true, stopLocked)
	if err != nil {
		t.Fatalf("DeleteAll --force: %v", err)
	}
	if len(deleted) != 1 || deleted[0] != id {
		t.Fatalf("deleted = %v, want [%s]", deleted, id)
	}
	if utils.VerifyProcessCmdline(pid, sock) {
		t.Errorf("orphan vmm pid %d still alive", pid)
	}
	if _, err := b.LoadRecord(ctx, id); err == nil {
		t.Error("record should be gone after force delete")
	}
	if entries := b.Metering.(*meteringcapture.Recorder).Entries(); len(entries) != 0 {
		t.Errorf("got %+v, want no ledger entry for a placeholder that never started", entries)
	}
}

func TestDeleteCreatingPlaceholderEmitsNoMetering(t *testing.T) {
	b, rec := newMeteringTestBackend(t)
	ctx := t.Context()
	const id = "vm-creating-rm"
	seedStoppedVMWithDirs(t, b, id)
	setVMState(t, b, id, types.VMStateCreating)

	deleted, err := b.DeleteAll(ctx, []string{id}, false, func(context.Context, string) error {
		t.Error("stopLocked must not run for a placeholder without a VMM")
		return nil
	})
	if err != nil || len(deleted) != 1 {
		t.Fatalf("DeleteAll = %v, %v; want [%s]", deleted, err, id)
	}
	if entries := rec.Entries(); len(entries) != 0 {
		t.Errorf("got %+v, want no ledger entry for a placeholder that never started", entries)
	}
}

func TestStopStaleStoppedRecordWithLiveVMMStillTransitions(t *testing.T) {
	b, id := newHibernateTestVM(t)
	ctx := t.Context()
	if err := b.UpdateRecord(ctx, id, func(r *VMRecord) error {
		r.State = types.VMStateStopped
		r.TransitionGeneration = 7
		r.NetSetup = types.NetSetup{
			NetBackend:     types.BackendCNI,
			NetworkConfigs: []*types.NetworkConfig{{}},
		}
		return nil
	}); err != nil {
		t.Fatalf("seed stale stopped record: %v", err)
	}
	quiesced := countQuiesces(b)

	err := b.StopOneLocked(ctx, id, terminateVMM)
	if err != nil {
		t.Fatalf("StopOneLocked: %v", err)
	}
	rec := recordOf(t, b, id)
	if rec.TransitionGeneration != 8 || rec.LastTransitionReason != types.TransitionStopUser {
		t.Fatalf("generation = %d, reason = %s; want 8/stop-user", rec.TransitionGeneration, rec.LastTransitionReason)
	}
	if *quiesced != 1 || rec.QuiescePending {
		t.Fatalf("quiesced = %d, pending = %v; want 1/false", *quiesced, rec.QuiescePending)
	}
}

func TestStopQuiescesWhenTheStoppedFlipFails(t *testing.T) {
	b, id := newHibernateTestVM(t)
	ctx := t.Context()
	seedCNINetSetup(t, b, id)
	quiesced := countQuiesces(b)
	store := b.Meta

	err := b.StopOneLocked(ctx, id, func(ctx context.Context, rec *VMRecord, sockPath string, pid int) error {
		b.Meta = busyStore{store}
		return terminateVMM(ctx, rec, sockPath, pid)
	})
	b.Meta = store
	if err != nil {
		t.Fatalf("StopOneLocked: %v", err)
	}
	if *quiesced != 1 {
		t.Fatalf("quiesced = %d, want 1 after the stopped flip failed", *quiesced)
	}
}

func TestStopSettlesWhenCanceledDuringTheTerminateGrace(t *testing.T) {
	b, id := newHibernateTestVM(t)
	seedCNINetSetup(t, b, id)
	quiesced := countQuiesces(b)
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()

	err := b.stopOneSequence(ctx, id, func(ctx context.Context, rec *VMRecord, sockPath string, pid int) error {
		cancel()
		return terminateVMM(ctx, rec, sockPath, pid)
	})
	if err != nil {
		t.Fatalf("stopOneSequence = %v, want the finished kill settled", err)
	}
	rec := recordOf(t, b, id)
	if rec.State != types.VMStateStopped || rec.LastTransitionReason != types.TransitionStopUser {
		t.Errorf("state = %s, reason = %s; want stopped/stop-user", rec.State, rec.LastTransitionReason)
	}
	if *quiesced != 1 || rec.QuiescePending {
		t.Errorf("quiesced = %d, pending = %v; want 1/false", *quiesced, rec.QuiescePending)
	}
}

func TestStopMarksErrorWhenCanceledWhileTheVMMSurvivesTheKill(t *testing.T) {
	b, id := newHibernateTestVM(t)
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	killErr := errors.New("still alive after SIGKILL")

	err := b.stopOneSequence(ctx, id, func(context.Context, *VMRecord, string, int) error {
		cancel()
		return killErr
	})
	if !errors.Is(err, killErr) {
		t.Fatalf("stopOneSequence = %v, want %v", err, killErr)
	}
	if rec := recordOf(t, b, id); rec.State != types.VMStateError {
		t.Errorf("state = %s, want error", rec.State)
	}
}

func TestStopSequenceFailsWhenTheStoppedFlipFails(t *testing.T) {
	b, id := newHibernateTestVM(t)
	store := b.Meta

	err := b.stopOneSequence(t.Context(), id, func(ctx context.Context, rec *VMRecord, sockPath string, pid int) error {
		b.Meta = busyStore{store}
		return terminateVMM(ctx, rec, sockPath, pid)
	})
	b.Meta = store
	if err == nil || !strings.Contains(err.Error(), "mark stopped") {
		t.Fatalf("stopOneSequence = %v, want the failed flip reported", err)
	}
	if err := b.stopOneSequence(t.Context(), id, nil); err != nil {
		t.Fatalf("rerun: %v", err)
	}
	if rec := recordOf(t, b, id); rec.State != types.VMStateStopped {
		t.Fatalf("state = %s, want the rerun to settle it stopped", rec.State)
	}
}

func TestStopSequenceFailsWhenTheQuiesceFails(t *testing.T) {
	b, id := newHibernateTestVM(t)
	seedCNINetSetup(t, b, id)
	fail := true
	b.SetNetwork(stubNetwork{quiesce: func(context.Context, *types.VM) error {
		if fail {
			return errors.New("netlink down")
		}
		return nil
	}})
	shutdown := terminateVMM

	if err := b.stopOneSequence(t.Context(), id, shutdown); err == nil || !strings.Contains(err.Error(), "quiesce network") {
		t.Fatalf("stopOneSequence = %v, want the failed quiesce reported", err)
	}
	if rec := recordOf(t, b, id); rec.State != types.VMStateStopped || !rec.QuiescePending {
		t.Fatalf("state = %s pending = %v, want stopped with the quiesce still pending", rec.State, rec.QuiescePending)
	}
	fail = false
	if err := b.stopOneSequence(t.Context(), id, shutdown); err != nil {
		t.Fatalf("rerun: %v", err)
	}
	if rec := recordOf(t, b, id); rec.QuiescePending {
		t.Fatal("the rerun must clear the pending quiesce")
	}
}

func TestStopFailureKeepsThePlacementOfALiveVMM(t *testing.T) {
	b, id := newHibernateTestVM(t)
	ctx := t.Context()
	if err := b.UpdateRecord(ctx, id, func(r *VMRecord) error {
		r.CPUSet, r.QueueCPUs = "8-15", "8-9"
		return nil
	}); err != nil {
		t.Fatalf("seed placement: %v", err)
	}
	if got := placementRows(t, b); got != id+"=8-9;" {
		t.Fatalf("placement rows before stop = %q, want %s=8-9;", got, id)
	}

	err := b.StopOneLocked(ctx, id, func(context.Context, *VMRecord, string, int) error {
		return errors.New("timeout after 5s")
	})
	if err == nil {
		t.Fatal("StopOneLocked = nil, want the shutdown error")
	}
	rec := recordOf(t, b, id)
	if rec.State != types.VMStateError {
		t.Fatalf("state = %s, want error", rec.State)
	}
	if rec.CPUSet != "8-15" || rec.QueueCPUs != "8-9" {
		t.Fatalf("cpuset %q queue_cpus %q after a failed stop of a live VMM, want 8-15/8-9 kept", rec.CPUSet, rec.QueueCPUs)
	}
	if got := placementRows(t, b); got != id+"=8-9;" {
		t.Fatalf("placement rows after a failed stop = %q, want the live VMM's row kept", got)
	}
}

func TestDeleteAllForceStopsUnderLock(t *testing.T) {
	b, id := newHibernateTestVM(t)
	ctx := t.Context()

	if _, err := b.DeleteAll(ctx, []string{id}, false, func(context.Context, string) error { return nil }); !errors.Is(err, ErrStateConflict) ||
		!strings.Contains(err.Error(), "running (force required)") {
		t.Fatalf("DeleteAll without force: %v, want running-requires-force error", err)
	}

	b.RuntimeFiles = []string{APISocketName}
	stopLocked := stopLockedWith(b, terminateVMM)
	deleted, err := b.DeleteAll(ctx, []string{id}, true, stopLocked)
	if err != nil {
		t.Fatalf("DeleteAll --force: %v", err)
	}
	if len(deleted) != 1 || deleted[0] != id {
		t.Fatalf("deleted = %v, want [%s]", deleted, id)
	}
	if _, err := b.LoadRecord(ctx, id); err == nil {
		t.Error("record should be gone after force delete")
	}
}

func TestDeleteAllRefusesLiveAPISocket(t *testing.T) {
	b, _ := newMeteringTestBackend(t)
	ctx := t.Context()
	const id = "vm-live-sock"
	runDir := seedStoppedVMWithDirs(t, b, id)
	ln, err := net.Listen("unix", SocketPath(runDir))
	if err != nil {
		t.Fatalf("listen: %v", err)
	}
	defer ln.Close()

	_, err = b.DeleteAll(ctx, []string{id}, true, func(context.Context, string) error { return nil })
	if err == nil || !strings.Contains(err.Error(), "still responsive") {
		t.Fatalf("DeleteAll: %v, want live-socket refusal", err)
	}
	if _, loadErr := b.LoadRecord(ctx, id); loadErr != nil {
		t.Error("record must survive a refused delete")
	}
}

func TestDeleteForceEmitsOneComputeStop(t *testing.T) {
	b, id := newHibernateTestVM(t)
	ctx := t.Context()
	rec := meteringcapture.New()
	b.Metering = rec
	if err := b.markStarted(ctx, id); err != nil {
		t.Fatalf("markStarted: %v", err)
	}

	b.RuntimeFiles = []string{APISocketName}
	stopLocked := stopLockedWith(b, func(context.Context, *VMRecord, string, int) error { return nil })
	if _, err := b.DeleteAll(ctx, []string{id}, true, stopLocked); err != nil {
		t.Fatalf("DeleteAll: %v", err)
	}

	stops := 0
	for _, e := range rec.Entries() {
		if e.Kind == metering.KindVMComputeStop {
			stops++
		}
	}
	if stops != 1 {
		t.Errorf("got %d vm.compute.stop for one start, want 1: %+v", stops, rec.Entries())
	}
}

func TestStopAppliesTheCallSpec(t *testing.T) {
	tests := []struct {
		name        string
		spec        StopSpec
		window      time.Duration
		wantPressed bool
		guestExits  bool
		minWait     time.Duration
	}{
		{name: "force terminates without asking the guest", spec: StopSpec{Force: true}, window: time.Hour},
		{name: "a zero timeout waits the configured window", spec: StopSpec{}, window: 200 * time.Millisecond, wantPressed: true, minWait: 200 * time.Millisecond},
		{name: "a negative timeout waits the configured window", spec: StopSpec{Timeout: -time.Second}, window: 200 * time.Millisecond, wantPressed: true, minWait: 200 * time.Millisecond},
		{name: "a timeout replaces the configured window", spec: StopSpec{Timeout: 50 * time.Millisecond}, window: time.Hour, wantPressed: true},
		{name: "no-escalate stops a guest that shuts down within the window", spec: StopSpec{NoEscalate: true}, window: time.Hour, wantPressed: true, guestExits: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			b, id := newHibernateTestVM(t)
			b.Conf = stopWindowConfig{BackendConfig: b.Conf, window: tt.window}
			vmmPID, err := utils.ReadPIDFile(b.PIDFilePath(recordOf(t, b, id).RunDir))
			if err != nil {
				t.Fatalf("read stub pid: %v", err)
			}
			pressed, terminated := false, false
			b.Press = func(context.Context, *http.Client) error {
				pressed = true
				if tt.guestExits {
					return syscall.Kill(vmmPID, syscall.SIGTERM)
				}
				return nil
			}
			b.Terminate = func(ctx context.Context, sockPath string, pid int) error {
				terminated = true
				return terminateFakeVMM(ctx, sockPath, pid)
			}
			ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
			defer cancel()

			start := time.Now()
			if _, err := b.Stop(ctx, []string{id}, tt.spec); err != nil {
				t.Fatalf("Stop: %v", err)
			}
			if pressed != tt.wantPressed {
				t.Errorf("pressed = %v, want %v", pressed, tt.wantPressed)
			}
			if terminated == tt.guestExits {
				t.Errorf("terminated = %v, want %v", terminated, !tt.guestExits)
			}
			if elapsed := time.Since(start); elapsed < tt.minWait {
				t.Errorf("Stop took %s, want at least %s", elapsed, tt.minWait)
			}
			if rec := recordOf(t, b, id); rec.State != types.VMStateStopped || rec.LastTransitionReason != types.TransitionStopUser {
				t.Errorf("state = %s, reason = %s; want stopped/stop-user", rec.State, rec.LastTransitionReason)
			}
		})
	}
}

func TestStopLeavesTheVMRunningWhenItNeverEscalates(t *testing.T) {
	pressErr := errors.New("vmm api down")
	tests := []struct {
		name    string
		spec    StopSpec
		press   error
		cancel  bool
		wantErr error
	}{
		{name: "no-escalate leaves a guest that ignores the press", spec: StopSpec{NoEscalate: true, Timeout: 50 * time.Millisecond}, wantErr: ErrStateConflict},
		{name: "no-escalate leaves a VM whose press fails", spec: StopSpec{NoEscalate: true}, press: pressErr, wantErr: pressErr},
		{name: "an interrupted wait leaves the VM running", spec: StopSpec{Timeout: time.Hour}, cancel: true, wantErr: context.Canceled},
		{name: "an interrupted wait leaves the VM running under no-escalate", spec: StopSpec{NoEscalate: true, Timeout: time.Hour}, cancel: true, wantErr: context.Canceled},
		{name: "an interrupted press leaves the VM running", spec: StopSpec{Timeout: time.Hour}, press: context.Canceled, cancel: true, wantErr: context.Canceled},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			b, id := newHibernateTestVM(t)
			rec := recordOf(t, b, id)
			sock := SocketPath(rec.RunDir)
			pid, err := utils.ReadPIDFile(b.PIDFilePath(rec.RunDir))
			if err != nil {
				t.Fatalf("read stub pid: %v", err)
			}
			ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
			defer cancel()
			b.Press = func(context.Context, *http.Client) error {
				if tt.cancel {
					cancel()
				}
				return tt.press
			}
			b.Terminate = func(context.Context, string, int) error {
				t.Error("Stop terminated the VMM")
				return nil
			}

			_, err = b.Stop(ctx, []string{id}, tt.spec)
			if !errors.Is(err, tt.wantErr) || !errors.Is(err, errLeftRunning) {
				t.Fatalf("Stop = %v, want %v and errLeftRunning", err, tt.wantErr)
			}
			if !utils.VerifyProcessCmdline(pid, sock) {
				t.Errorf("vmm pid %d is gone", pid)
			}
			if got := recordOf(t, b, id); got.State != types.VMStateRunning || got.TransitionGeneration != rec.TransitionGeneration {
				t.Errorf("state = %s generation = %d; want running/%d", got.State, got.TransitionGeneration, rec.TransitionGeneration)
			}
		})
	}
}

func TestDeleteForceNeverAsksTheGuest(t *testing.T) {
	b, id := newHibernateTestVM(t)
	b.Press = func(context.Context, *http.Client) error {
		t.Error("Delete --force pressed the power button")
		return nil
	}
	b.Terminate = terminateFakeVMM
	b.RuntimeFiles = []string{APISocketName}

	if _, err := b.Delete(t.Context(), []string{id}, true); err != nil {
		t.Fatalf("Delete --force: %v", err)
	}
}

type stopWindowConfig struct {
	BackendConfig
	window time.Duration
}

func (c stopWindowConfig) StopTimeout() time.Duration { return c.window }

func shortTempDir(t *testing.T) string {
	t.Helper()
	dir, err := os.MkdirTemp("/tmp", "cocoon-test-")
	if err != nil {
		t.Fatalf("temp dir: %v", err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(dir) })
	return dir
}

func terminateVMM(ctx context.Context, _ *VMRecord, sockPath string, pid int) error {
	return terminateFakeVMM(ctx, sockPath, pid)
}

func stopLockedWith(b *Backend, shutdown ProcessHook) VMOp {
	return func(ctx context.Context, id string) error { return b.StopOneLocked(ctx, id, shutdown) }
}

func terminateFakeVMM(ctx context.Context, sockPath string, pid int) error {
	return utils.TerminateProcess(ctx, pid, sockPath, time.Second)
}
