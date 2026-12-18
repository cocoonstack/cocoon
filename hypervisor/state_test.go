package hypervisor

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/cocoonstack/cocoon/meta/contracttest"
	"github.com/cocoonstack/cocoon/metering"
	meteringcapture "github.com/cocoonstack/cocoon/metering/capture"
	"github.com/cocoonstack/cocoon/types"
	"github.com/cocoonstack/cocoon/utils"
)

func TestMarkStartedEmitsComputeStart(t *testing.T) {
	b, rec := newMeteringTestBackend(t)
	ctx := t.Context()
	seedVMRecord(t, b, "vm1", 2, 4<<30, 10<<30, false)

	if err := b.markStarted(ctx, "vm1"); err != nil {
		t.Fatalf("markStarted: %v", err)
	}
	entries := rec.Entries()
	if len(entries) != 1 {
		t.Fatalf("got %d entries, want 1", len(entries))
	}
	e := entries[0]
	if e.Kind != metering.KindVMComputeStart {
		t.Errorf("got kind %q, want %q", e.Kind, metering.KindVMComputeStart)
	}
	if e.Reason != metering.ReasonBoot {
		t.Errorf("got reason %q, want boot for first-time start", e.Reason)
	}
	if e.VMID != "vm1" || e.Hypervisor != "test-hv" {
		t.Errorf("identity wrong: %+v", e)
	}
	if e.Shape.CPU != 2 || e.Shape.MemBytes != 4<<30 || e.Shape.StorageBytes != 10<<30 {
		t.Errorf("shape wrong: %+v", e.Shape)
	}
}

func TestMarkStartedReasonRestartWhenAlreadyBooted(t *testing.T) {
	b, rec := newMeteringTestBackend(t)
	ctx := t.Context()
	seedVMRecord(t, b, "vm1", 1, 1<<30, 10<<30, true)

	if err := b.markStarted(ctx, "vm1"); err != nil {
		t.Fatalf("markStarted: %v", err)
	}
	entries := rec.Entries()
	if len(entries) != 1 || entries[0].Reason != metering.ReasonRestart {
		t.Errorf("got %+v, want one entry with reason restart", entries)
	}
}

func TestUpdateStateEmitsOnlyOnRunningToStopped(t *testing.T) {
	b, rec := newMeteringTestBackend(t)
	ctx := t.Context()
	seedVMRecord(t, b, "vm1", 1, 1<<30, 10<<30, true)

	if err := b.updateState(ctx, "vm1", types.VMStateStopped); err != nil {
		t.Fatalf("updateState(stopped from created): %v", err)
	}
	if got := rec.Entries(); len(got) != 0 {
		t.Errorf("Created→Stopped emitted %d; want 0", len(got))
	}

	if err := b.markStarted(ctx, "vm1"); err != nil {
		t.Fatalf("markStarted: %v", err)
	}
	rec.Reset()

	if err := b.updateState(ctx, "vm1", types.VMStateStopped); err != nil {
		t.Fatalf("updateState(stopped): %v", err)
	}
	entries := rec.Entries()
	if len(entries) != 1 || entries[0].Kind != metering.KindVMComputeStop || entries[0].Reason != metering.ReasonStopUser {
		t.Fatalf("Running→Stopped: got %+v, want one compute.stop reason=user", entries)
	}

	if err := b.markStarted(ctx, "vm1"); err != nil {
		t.Fatalf("markStarted (relaunch): %v", err)
	}
	rec.Reset()
	if err := b.updateState(ctx, "vm1", types.VMStateError); err != nil {
		t.Fatalf("updateState(error): %v", err)
	}
	if got := rec.Entries(); len(got) != 0 {
		t.Errorf("Running→Error must not emit; got %d entries", len(got))
	}
}

func TestPrepareStartClosesIntervalAfterMarkError(t *testing.T) {
	b, rec := newMeteringTestBackend(t)
	ctx := t.Context()
	seedRunningVM(t, b, "vm1", 2, 2<<30, 20<<30)

	b.markError(ctx, "vm1")
	if got := rec.Entries(); len(got) != 0 {
		t.Fatalf("markError emitted %d; want 0", len(got))
	}
	loaded := recordOf(t, b, "vm1")
	if loaded.StoppedAt != nil {
		t.Errorf("markError must not write StoppedAt; got %v", loaded.StoppedAt)
	}

	prep, err := b.prepareStart(ctx, "vm1", nil, StartSpec{})
	if err != nil {
		t.Fatalf("prepareStart: %v", err)
	}
	if prep == nil {
		t.Fatal("prepareStart returned nil")
	}
	entries := rec.Entries()
	if len(entries) != 1 || entries[0].Kind != metering.KindVMComputeStop || entries[0].Reason != metering.ReasonStopCrash {
		t.Fatalf("got %+v, want one compute.stop reason=stop-crash", entries)
	}
}

func TestStopAfterMarkErrorEmitsComputeStop(t *testing.T) {
	b, rec := newMeteringTestBackend(t)
	ctx := t.Context()
	seedRunningVM(t, b, "vm1", 2, 2<<30, 20<<30)
	b.markError(ctx, "vm1")
	rec.Reset()

	if err := b.updateState(ctx, "vm1", types.VMStateStopped); err != nil {
		t.Fatalf("updateState(stopped): %v", err)
	}
	entries := rec.Entries()
	if len(entries) != 1 || entries[0].Kind != metering.KindVMComputeStop || entries[0].Reason != metering.ReasonStopUser {
		t.Fatalf("got %+v, want one compute.stop reason=user", entries)
	}
	loaded := recordOf(t, b, "vm1")
	if loaded.StoppedAt == nil {
		t.Error("StoppedAt nil after Stopped transition")
	}
}

func TestEmitDeleteCloseClosesIntervalAfterMarkError(t *testing.T) {
	b, rec := newMeteringTestBackend(t)
	ctx := t.Context()
	seedRunningVM(t, b, "vm1", 2, 2<<30, 20<<30)
	b.markError(ctx, "vm1")
	rec.Reset()

	loaded := recordOf(t, b, "vm1")
	if !hasOpenComputeInterval(loaded) {
		t.Fatal("interval should still be open after markError")
	}

	b.emitDeleteClose(ctx, "vm1", shapeFromConfig(loaded.Config), metering.ReasonStopCrash, hasOpenComputeInterval(loaded))
	entries := rec.Entries()
	if len(entries) != 2 || entries[0].Kind != metering.KindVMComputeStop || entries[1].Kind != metering.KindVMStorageStop {
		t.Fatalf("entries = %+v, want compute.stop then storage.stop", entries)
	}
}

func TestPrepareStartClosesStaleInterval(t *testing.T) {
	b, rec := newMeteringTestBackend(t)
	ctx := t.Context()
	seedRunningVM(t, b, "vm1", 2, 2<<30, 20<<30)
	rec.Reset()

	prep, err := b.prepareStart(ctx, "vm1", nil, StartSpec{})
	if err != nil {
		t.Fatalf("prepareStart: %v", err)
	}
	if prep == nil {
		t.Fatal("prepareStart returned nil (treated as already-running)")
	}
	entries := rec.Entries()
	if len(entries) != 1 || entries[0].Kind != metering.KindVMComputeStop || entries[0].Reason != metering.ReasonStopCrash {
		t.Fatalf("got %+v, want one compute.stop reason=stop-crash", entries)
	}
	loaded := recordOf(t, b, "vm1")
	if loaded.State != types.VMStateStopped {
		t.Errorf("State=%s, want Stopped", loaded.State)
	}
	if loaded.StoppedAt == nil {
		t.Error("StoppedAt nil")
	}
}

func TestFinalizeCloneEmitsCloneEntries(t *testing.T) {
	b, rec := newMeteringTestBackend(t)
	ctx := t.Context()
	seedVMRecord(t, b, "vm1", 2, 2<<30, 20<<30, false)

	info := &types.VM{
		ID:         "vm1",
		Hypervisor: b.Typ,
		State:      types.VMStateRunning,
		Config:     types.VMConfig{CPU: 2, Memory: 2 << 30, Storage: 20 << 30},
	}
	if err := b.FinalizeClone(ctx, "vm1", info, nil, nil, "snap-source", metering.ReasonClone); err != nil {
		t.Fatalf("FinalizeClone: %v", err)
	}
	entries := rec.Entries()
	if len(entries) != 2 {
		t.Fatalf("got %d entries, want 2 (storage.start + compute.start)", len(entries))
	}
	for _, e := range entries {
		if e.Reason != metering.ReasonClone {
			t.Errorf("kind %s reason %q, want clone", e.Kind, e.Reason)
		}
		if e.SourceSnapshotID != "snap-source" {
			t.Errorf("kind %s source_snapshot_id %q, want snap-source", e.Kind, e.SourceSnapshotID)
		}
	}
	if entries[0].Kind != metering.KindVMStorageStart || entries[1].Kind != metering.KindVMComputeStart {
		t.Errorf("ordering wrong: %s then %s", entries[0].Kind, entries[1].Kind)
	}
}

func TestFinalizeCloneAndRestoreReturnTheCommittedVM(t *testing.T) {
	b, _ := newMeteringTestBackend(t)
	ctx := t.Context()
	seedVMRecord(t, b, "vm1", 2, 2<<30, 20<<30, false)
	info := &types.VM{ID: "vm1", Hypervisor: b.Typ, State: types.VMStateRunning, Config: types.VMConfig{CPU: 2, Memory: 2 << 30, Storage: 20 << 30}}
	if err := b.FinalizeClone(ctx, "vm1", info, nil, nil, "snap-source", metering.ReasonClone); err != nil {
		t.Fatalf("FinalizeClone: %v", err)
	}
	if got := recordOf(t, b, "vm1"); info.LastTransitionReason != types.TransitionClone || info.TransitionGeneration != got.TransitionGeneration {
		t.Fatalf("clone returned reason %q generation %d, want clone and the committed %d", info.LastTransitionReason, info.TransitionGeneration, got.TransitionGeneration)
	}
	stopped := time.Now()
	if err := b.UpdateRecord(ctx, "vm1", func(r *VMRecord) error {
		markTransition(r, types.VMStateStopped, types.TransitionStopUser, stopped)
		r.StoppedAt = &stopped
		return nil
	}); err != nil {
		t.Fatalf("stop: %v", err)
	}
	rec := recordOf(t, b, "vm1")
	vm, err := b.FinalizeRestore(ctx, "vm1", &rec.Config, rec, 4242)
	if err != nil {
		t.Fatalf("FinalizeRestore: %v", err)
	}
	if got := recordOf(t, b, "vm1"); vm.StoppedAt != nil || vm.LastTransitionReason != types.TransitionRestore || vm.TransitionGeneration != got.TransitionGeneration || vm.PID != 4242 {
		t.Fatalf("restore returned stopped_at %v reason %q generation %d pid %d, want nil, restore, the committed %d, 4242", vm.StoppedAt, vm.LastTransitionReason, vm.TransitionGeneration, vm.PID, got.TransitionGeneration)
	}
}

func TestDirectRestoreSequenceEmitsComputeStopThenTransition(t *testing.T) {
	b, rec := newMeteringTestBackend(t)
	ctx := t.Context()
	seedRunningVM(t, b, "vm1", 2, 2<<30, 20<<30)

	newCfg := &types.VMConfig{CPU: 4, Memory: 4 << 30, Storage: 30 << 30}
	spec := RestoreSpec{
		VMCfg:            newCfg,
		SourceSnapshotID: "snap-src",
		Preflight:        func(string, *VMRecord) error { return nil },
		Kill:             func(context.Context, string, *VMRecord) error { return nil },
		Clean:            func(string) error { return nil },
		CloneFiles:       func(string, string) error { return nil },
		AfterExtract: func(_ context.Context, vmID string, vmCfg *types.VMConfig, _ *VMRecord) (*types.VM, error) {
			return &types.VM{ID: vmID, Hypervisor: b.Typ, State: types.VMStateRunning, Config: *vmCfg}, nil
		},
	}
	if _, err := b.DirectRestoreSequence(ctx, "vm1", spec, t.TempDir()); err != nil {
		t.Fatalf("DirectRestoreSequence: %v", err)
	}

	entries := rec.Entries()

	if len(entries) != 4 {
		t.Fatalf("got %d entries, want 4", len(entries))
	}
	wantOrder := []metering.Kind{
		metering.KindVMComputeStop,
		metering.KindVMStorageStop, metering.KindVMStorageStart, metering.KindVMComputeStart,
	}
	for i, want := range wantOrder {
		if entries[i].Kind != want {
			t.Errorf("entries[%d].Kind = %s, want %s", i, entries[i].Kind, want)
		}
		if entries[i].Reason != metering.ReasonRestore {
			t.Errorf("entries[%d].Reason = %q, want restore", i, entries[i].Reason)
		}
		if entries[i].SourceSnapshotID != "snap-src" {
			t.Errorf("entries[%d].SourceSnapshotID = %q, want snap-src", i, entries[i].SourceSnapshotID)
		}
	}

	for i := range 2 {
		if entries[i].Shape.CPU != 2 {
			t.Errorf("close entry %d cpu=%d, want 2 (old shape)", i, entries[i].Shape.CPU)
		}
	}
	for i := 2; i < 4; i++ {
		if entries[i].Shape.CPU != 4 {
			t.Errorf("open entry %d cpu=%d, want 4 (new shape)", i, entries[i].Shape.CPU)
		}
	}
}

func TestDirectRestoreSequenceEmitsOnlyComputeStopOnPopulateFailure(t *testing.T) {
	b, rec := newMeteringTestBackend(t)
	ctx := t.Context()
	seedRunningVM(t, b, "vm1", 2, 2<<30, 20<<30)

	spec := RestoreSpec{
		VMCfg:            &types.VMConfig{CPU: 4, Memory: 4 << 30, Storage: 30 << 30},
		SourceSnapshotID: "snap-src",
		Preflight:        func(string, *VMRecord) error { return nil },
		Kill:             func(context.Context, string, *VMRecord) error { return nil },
		Clean:            func(string) error { return nil },
		CloneFiles:       func(string, string) error { return errors.New("populate boom") },
		AfterExtract: func(_ context.Context, _ string, _ *types.VMConfig, _ *VMRecord) (*types.VM, error) {
			t.Fatal("AfterExtract should not run when Populate fails")
			return nil, nil
		},
	}
	if _, err := b.DirectRestoreSequence(ctx, "vm1", spec, t.TempDir()); err == nil {
		t.Fatal("expected error from populate failure")
	}
	entries := rec.Entries()
	if len(entries) != 1 {
		t.Fatalf("got %d entries, want 1 (compute.stop only; storage stays open)", len(entries))
	}
	if entries[0].Kind != metering.KindVMComputeStop {
		t.Errorf("entries[0].Kind = %s, want compute.stop", entries[0].Kind)
	}
}

func TestStartAllOnlyEmitsForActuallyLaunched(t *testing.T) {
	b, running := newHibernateTestVM(t)
	rec := meteringcapture.New()
	b.Metering = rec
	ctx := t.Context()
	seedVMRecord(t, b, "vm-stopped", 1, 1<<30, 10<<30, false)
	seedRunningVM(t, b, "vm-stale", 2, 2<<30, 20<<30)

	startOne := func(ctx context.Context, id string, scan *utils.ProcScan) error {
		return b.StartSequence(ctx, id, scan, StartSpec{
			Launch:          func(context.Context, *VMRecord, string) (int, error) { return 4242, nil },
			ConvergeRunning: func(context.Context, *VMRecord, string, int) error { return nil },
		})
	}

	succeeded, err := b.StartAll(ctx, []string{"vm-stopped", running, "vm-stale"}, startOne)
	if err != nil {
		t.Fatalf("StartAll: %v", err)
	}
	if len(succeeded) != 3 {
		t.Errorf("succeeded %v, want 3", succeeded)
	}

	entries := rec.Entries()
	if len(entries) != 3 {
		t.Fatalf("got %d entries, want 3 (vm-stopped: start; vm-stale: stop-crash + start; live VMM: none)", len(entries))
	}
	byVM := map[string][]metering.Entry{}
	for _, e := range entries {
		byVM[e.VMID] = append(byVM[e.VMID], e)
	}
	if got := byVM[running]; len(got) != 0 {
		t.Errorf("%s emitted %d entries; want 0", running, len(got))
	}
	if got := byVM["vm-stopped"]; len(got) != 1 || got[0].Kind != metering.KindVMComputeStart || got[0].Reason != metering.ReasonBoot {
		t.Errorf("vm-stopped: got %+v, want 1× compute.start reason=boot", got)
	}
	stale := byVM["vm-stale"]
	if len(stale) != 2 {
		t.Fatalf("vm-stale: got %d entries, want 2 (stop-crash close + restart open)", len(stale))
	}
	if stale[0].Kind != metering.KindVMComputeStop || stale[0].Reason != metering.ReasonStopCrash {
		t.Errorf("vm-stale[0]: got kind=%s reason=%q, want compute.stop reason=stop-crash", stale[0].Kind, stale[0].Reason)
	}
	if stale[1].Kind != metering.KindVMComputeStart || stale[1].Reason != metering.ReasonRestart {
		t.Errorf("vm-stale[1]: got kind=%s reason=%q, want compute.start reason=restart", stale[1].Kind, stale[1].Reason)
	}
}

func TestFinalizeCreateEmitsStorageStart(t *testing.T) {
	b, rec := newMeteringTestBackend(t)
	ctx := t.Context()

	seedVMRecord(t, b, "vm1", 2, 2<<30, 20<<30, false)

	info := &types.VM{
		ID:         "vm1",
		Hypervisor: b.Typ,
		Config:     types.VMConfig{CPU: 2, Memory: 2 << 30, Storage: 20 << 30},
	}
	if err := b.finalizeCreate(ctx, "vm1", info, nil, nil); err != nil {
		t.Fatalf("finalizeCreate: %v", err)
	}
	entries := rec.Entries()
	if len(entries) != 1 {
		t.Fatalf("got %d entries, want 1", len(entries))
	}
	e := entries[0]
	if e.Kind != metering.KindVMStorageStart || e.VMID != "vm1" || e.Reason != metering.ReasonBoot {
		t.Errorf("got %+v, want storage.start vm1 reason boot", e)
	}
	if e.Shape.StorageBytes != 20<<30 {
		t.Errorf("got storage %d, want %d", e.Shape.StorageBytes, int64(20<<30))
	}
}

func TestDeleteAfterErrorEmitsOnlyStorageStop(t *testing.T) {
	b, rec := newMeteringTestBackend(t)
	ctx := t.Context()
	seedVMRecord(t, b, "vm1", 2, 2<<30, 20<<30, true)
	if err := b.markStarted(ctx, "vm1"); err != nil {
		t.Fatalf("markStarted: %v", err)
	}
	if err := b.updateState(ctx, "vm1", types.VMStateStopped); err != nil {
		t.Fatalf("updateState(stopped): %v", err)
	}
	if err := b.updateState(ctx, "vm1", types.VMStateError); err != nil {
		t.Fatalf("updateState(error): %v", err)
	}
	rec.Reset()

	b.emitDeleteClose(ctx, "vm1", metering.Shape{CPU: 2, MemBytes: 2 << 30, StorageBytes: 20 << 30}, metering.ReasonStopCrash, hasOpenComputeInterval(recordOf(t, b, "vm1")))
	entries := rec.Entries()
	if len(entries) != 1 || entries[0].Kind != metering.KindVMStorageStop {
		t.Fatalf("post-Error delete: got %+v, want one storage.stop", entries)
	}
}

func TestReconcileToRunningFromError(t *testing.T) {
	b, rec := newMeteringTestBackend(t)
	ctx := t.Context()
	seedRunningVM(t, b, "vm1", 2, 2<<30, 20<<30)
	b.markError(ctx, "vm1")
	rec.Reset()

	b.ReconcileToRunning(ctx, "vm1")

	loaded := recordOf(t, b, "vm1")
	if loaded.State != types.VMStateRunning {
		t.Errorf("State=%s, want Running", loaded.State)
	}
	if loaded.StoppedAt != nil {
		t.Errorf("StoppedAt=%v, want nil", loaded.StoppedAt)
	}
	if !hasOpenComputeInterval(loaded) {
		t.Error("compute interval should be open after reconcile")
	}
	if got := rec.Entries(); len(got) != 0 {
		t.Errorf("reconcile must not emit ledger entries; got %d", len(got))
	}
}

func TestReconcileToRunningLeavesAnUncommittedRestore(t *testing.T) {
	b, _ := newMeteringTestBackend(t)
	ctx := t.Context()
	seedRunningVM(t, b, "vm1", 2, 2<<30, 20<<30)
	b.markError(ctx, "vm1")
	runDir := t.TempDir()
	if err := b.UpdateRecord(ctx, "vm1", func(r *VMRecord) error {
		r.RunDir = runDir
		return nil
	}); err != nil {
		t.Fatalf("seed: %v", err)
	}
	if err := os.WriteFile(filepath.Join(runDir, restoreDirtyName), nil, 0o600); err != nil {
		t.Fatalf("mk tombstone: %v", err)
	}
	before := recordOf(t, b, "vm1")

	b.ReconcileToRunning(ctx, "vm1")

	loaded := recordOf(t, b, "vm1")
	if loaded.State != types.VMStateError || !loaded.StartedAt.Equal(*before.StartedAt) {
		t.Errorf("state %s started %v, want the uncommitted restore left as %s started %v", loaded.State, loaded.StartedAt, before.State, before.StartedAt)
	}
}

func TestReconcileToRunningOrphanLaunchEmitsStart(t *testing.T) {
	b, rec := newMeteringTestBackend(t)
	ctx := t.Context()
	seedVMRecord(t, b, "vm1", 2, 2<<30, 20<<30, false)

	b.ReconcileToRunning(ctx, "vm1")

	loaded := recordOf(t, b, "vm1")
	if loaded.State != types.VMStateRunning {
		t.Errorf("State=%s, want Running", loaded.State)
	}
	if !loaded.FirstBooted {
		t.Error("FirstBooted should be true after orphan reconcile")
	}
	if !hasOpenComputeInterval(loaded) {
		t.Error("compute interval should be open after orphan reconcile")
	}
	entries := rec.Entries()
	if len(entries) != 1 || entries[0].Kind != metering.KindVMComputeStart || entries[0].Reason != metering.ReasonBoot {
		t.Fatalf("got %+v, want one compute.start reason=boot", entries)
	}
}

func TestReconcileToRunningOrphanLaunchAfterFirstBoot(t *testing.T) {
	b, rec := newMeteringTestBackend(t)
	ctx := t.Context()
	seedVMRecord(t, b, "vm1", 1, 1<<30, 10<<30, true)

	b.ReconcileToRunning(ctx, "vm1")

	entries := rec.Entries()
	if len(entries) != 1 || entries[0].Reason != metering.ReasonRestart {
		t.Fatalf("got %+v, want one compute.start reason=restart", entries)
	}
}

func TestReconcileToRunningIdempotent(t *testing.T) {
	b, rec := newMeteringTestBackend(t)
	ctx := t.Context()
	seedRunningVM(t, b, "vm1", 2, 2<<30, 20<<30)
	rec.Reset()

	b.ReconcileToRunning(ctx, "vm1")

	if got := rec.Entries(); len(got) != 0 {
		t.Errorf("idempotent reconcile must not emit; got %d", len(got))
	}
	loaded := recordOf(t, b, "vm1")
	if loaded.State != types.VMStateRunning {
		t.Errorf("State=%s, want Running (unchanged)", loaded.State)
	}
}

func TestNewBackendNilRecorderDefaultsToNop(t *testing.T) {
	b := newNetTestBackend(t)
	if _, ok := b.Metering.(metering.NopRecorder); !ok {
		t.Fatalf("nil recorder should default to NopRecorder, got %T", b.Metering)
	}
	ctx := t.Context()
	seedVMRecord(t, b, "vm1", 1, 1<<30, 10<<30, false)
	if err := b.markStarted(ctx, "vm1"); err != nil {
		t.Errorf("markStarted with NopRecorder: %v", err)
	}
}

func TestPrepareStartRefusesQuarantined(t *testing.T) {
	b, _ := newMeteringTestBackend(t)
	ctx := t.Context()
	seedVMRecord(t, b, "vm1", 1, 1<<30, 10<<30, true)

	b.quarantineVM(ctx, "vm1", "partial snapshot merge")
	if _, err := b.prepareStart(ctx, "vm1", nil, StartSpec{}); !errors.Is(err, ErrStateConflict) || !strings.Contains(err.Error(), "quarantined") {
		t.Fatalf("prepareStart = %v, want the quarantine refusal", err)
	}

	if err := b.updateState(ctx, "vm1", types.VMStateStopped); err != nil {
		t.Fatalf("updateState: %v", err)
	}
	if _, err := b.prepareStart(ctx, "vm1", nil, StartSpec{}); !errors.Is(err, ErrStateConflict) || !strings.Contains(err.Error(), "quarantined") {
		t.Fatalf("prepareStart = %v, want the quarantine refusal after stop rewrote the state", err)
	}
}

func TestPrepareStartRefusesInterruptedRestore(t *testing.T) {
	b, _ := newMeteringTestBackend(t)
	ctx := t.Context()
	const id = "vm-staging"
	runDir := seedStoppedVMWithDirs(t, b, id)
	if err := os.WriteFile(filepath.Join(runDir, restoreDirtyName), nil, 0o600); err != nil {
		t.Fatalf("mk tombstone: %v", err)
	}
	if _, err := b.prepareStart(ctx, id, nil, StartSpec{}); !errors.Is(err, ErrStateConflict) || !strings.Contains(err.Error(), "interrupted restore") {
		t.Fatalf("prepareStart = %v, want the interrupted-restore refusal", err)
	}
}

func TestPrepareStartClearsATombstoneOlderThanTheCommittedRestore(t *testing.T) {
	b, _ := newMeteringTestBackend(t)
	ctx := t.Context()
	const id = "vm-restored"
	runDir := seedStoppedVMWithDirs(t, b, id)
	marker := filepath.Join(runDir, restoreDirtyName)
	if err := os.WriteFile(marker, nil, 0o600); err != nil {
		t.Fatalf("mk tombstone: %v", err)
	}
	written := time.Now().Add(-time.Minute)
	if err := os.Chtimes(marker, written, written); err != nil {
		t.Fatalf("age tombstone: %v", err)
	}
	if err := b.UpdateRecord(ctx, id, func(r *VMRecord) error {
		r.StartedAt = new(written.Add(time.Second))
		return nil
	}); err != nil {
		t.Fatalf("seed: %v", err)
	}
	if _, err := b.prepareStart(ctx, id, nil, StartSpec{}); err != nil && strings.Contains(err.Error(), "interrupted restore") {
		t.Fatalf("prepareStart refused a tombstone older than the committed restore: %v", err)
	}
	if _, err := os.Stat(marker); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("stale tombstone still present: %v", err)
	}
}

func TestPrepareStartRefusesCreating(t *testing.T) {
	b, _ := newMeteringTestBackend(t)
	ctx := t.Context()
	if err := b.ReserveVM(ctx, "vm1", &types.VMConfig{Name: "n1"}, nil, t.TempDir(), t.TempDir()); err != nil {
		t.Fatalf("ReserveVM: %v", err)
	}
	if _, err := b.prepareStart(ctx, "vm1", nil, StartSpec{}); !errors.Is(err, ErrStateConflict) || !strings.Contains(err.Error(), "still being created") {
		t.Fatalf("prepareStart = %v, want the creating-placeholder refusal", err)
	}
}

func TestReserveVMRefusesATakenNameOrID(t *testing.T) {
	b, _ := newMeteringTestBackend(t)
	ctx := t.Context()
	if err := b.ReserveVM(ctx, "vm1", &types.VMConfig{Name: "n1"}, nil, t.TempDir(), t.TempDir()); err != nil {
		t.Fatalf("ReserveVM: %v", err)
	}
	err := b.ReserveVM(ctx, "vm2", &types.VMConfig{Name: "n1"}, nil, t.TempDir(), t.TempDir())
	if want := `vm name "n1" already exists (id: vm1)`; !errors.Is(err, ErrExists) || err.Error() != want {
		t.Fatalf("ReserveVM under a taken name = %v, want ErrExists with %q", err, want)
	}
	err = b.ReserveVM(ctx, "vm1", &types.VMConfig{Name: "n2"}, nil, t.TempDir(), t.TempDir())
	if want := `id collision "vm1" (retry)`; !errors.Is(err, ErrExists) || err.Error() != want {
		t.Fatalf("ReserveVM under a taken id = %v, want ErrExists with %q", err, want)
	}
}

func TestForcedRetryStateOps(t *testing.T) {
	const typ = "test-hv"
	dir := t.TempDir()
	rec := meteringcapture.New()
	b := &Backend{
		Typ:      typ,
		NS:       VMNamespaceName(typ),
		Conf:     meteringStubConfig{rootDir: dir, vmRunRoot: dir},
		Meta:     contracttest.ForcedRetry(testNamespace(t, typ, dir)),
		Metering: rec,
	}
	ctx := t.Context()
	seedVMRecord(t, b, "vm1", 2, 1<<30, 10<<30, false)

	if err := b.markStarted(ctx, "vm1"); err != nil {
		t.Fatalf("markStarted under forced retry: %v", err)
	}
	if starts := rec.Entries(); len(starts) != 1 || starts[0].Kind != metering.KindVMComputeStart {
		t.Fatalf("want exactly one compute.start, got %+v", starts)
	}
	rec.Reset()

	if err := b.updateState(ctx, "vm1", types.VMStateStopped); err != nil {
		t.Fatalf("updateState under forced retry: %v", err)
	}
	if stops := rec.Entries(); len(stops) != 1 || stops[0].Kind != metering.KindVMComputeStop {
		t.Fatalf("want exactly one compute.stop, got %+v", stops)
	}
	loaded, err := b.LoadRecord(ctx, "vm1")
	if err != nil || loaded.State != types.VMStateStopped {
		t.Fatalf("state after forced-retry ops: %+v %v", loaded, err)
	}
}

type stubBackendConfig struct {
	rootDir   string
	indexFile string
	indexLock string
}

func (c stubBackendConfig) RootDirPath() string { return c.rootDir }

func (stubBackendConfig) BinaryName() string                  { return "stub-vmm" }
func (stubBackendConfig) PIDFileName() string                 { return "stub.pid" }
func (stubBackendConfig) TerminateGracePeriod() time.Duration { return time.Second }
func (stubBackendConfig) SocketWaitTimeout() time.Duration    { return time.Second }
func (stubBackendConfig) EffectivePoolSize() int              { return 1 }
func (stubBackendConfig) EnsureDirs() error                   { return nil }
func (stubBackendConfig) StopTimeout() time.Duration          { return time.Second }
func (stubBackendConfig) RunDir() string                      { panic("RunDir: not implemented in stub") }

func (stubBackendConfig) LogDir() string { panic("LogDir: not implemented in stub") }

func (stubBackendConfig) VMRunDir(string) string { panic("VMRunDir: not implemented in stub") }

func (stubBackendConfig) VMLogDir(string) string { panic("VMLogDir: not implemented in stub") }

func (c stubBackendConfig) CgroupParentDir() string { return filepath.Join(c.rootDir, "cgroup") }

func (stubBackendConfig) CgroupCPUFence() string { return "" }

type meteringStubConfig struct {
	stubBackendConfig
	vmRunRoot string
}

func (c meteringStubConfig) VMRunDir(string) string { return c.vmRunRoot }

func (c meteringStubConfig) VMLogDir(string) string { return c.vmRunRoot }

func (c meteringStubConfig) RunDir() string { return c.vmRunRoot }

func (c meteringStubConfig) LogDir() string { return c.vmRunRoot }

func newDiskStubConfig(t *testing.T) stubBackendConfig {
	dir := t.TempDir()
	return stubBackendConfig{
		rootDir:   dir,
		indexFile: filepath.Join(dir, "index.json"),
		indexLock: filepath.Join(dir, "index.lock"),
	}
}

func newMeteringTestBackend(t *testing.T) (*Backend, *meteringcapture.Recorder) {
	t.Helper()
	const typ = "test-hv"
	dir := t.TempDir()
	store := testNamespace(t, typ, dir)
	rec := meteringcapture.New()
	return &Backend{
		Typ:      typ,
		NS:       VMNamespaceName(typ),
		Conf:     meteringStubConfig{rootDir: dir, vmRunRoot: dir},
		Meta:     store,
		Metering: rec,
	}, rec
}

func seedVMRecord(t *testing.T, b *Backend, id string, cpu int, mem, storage int64, firstBooted bool) {
	t.Helper()
	if err := b.update(t.Context(), func(tx *vmTx) error {
		return tx.Put(id, &VMRecord{
			ID:          id,
			Hypervisor:  b.Typ,
			Config:      types.VMConfig{CPU: cpu, Memory: mem, Storage: storage},
			FirstBooted: firstBooted,

			RunDir: t.TempDir(),
			LogDir: t.TempDir(),
		})
	}); err != nil {
		t.Fatalf("seed: %v", err)
	}
}

func seedRunningVM(t *testing.T, b *Backend, id string, cpu int, mem, storage int64) {
	t.Helper()
	seedVMRecord(t, b, id, cpu, mem, storage, true)
	if err := b.UpdateRecord(t.Context(), id, func(r *VMRecord) error {
		r.State = types.VMStateRunning
		r.StartedAt = new(time.Now())
		return nil
	}); err != nil {
		t.Fatalf("set running: %v", err)
	}
}

func setVMState(t *testing.T, b *Backend, id string, state types.VMState) {
	t.Helper()
	if err := b.UpdateRecord(t.Context(), id, func(r *VMRecord) error {
		r.State = state
		return nil
	}); err != nil {
		t.Fatalf("set %s state %s: %v", id, state, err)
	}
}
