package hypervisor

import (
	"archive/tar"
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/cocoonstack/cocoon/meta"
	"github.com/cocoonstack/cocoon/types"
	"github.com/cocoonstack/cocoon/utils"
)

func TestFailRestoreSparesStoppedOrigin(t *testing.T) {
	b, _ := newMeteringTestBackend(t)
	tests := []struct {
		name   string
		origin types.VMState
		want   types.VMState
	}{
		{"stopped origin stays stopped (wake retryable)", types.VMStateStopped, types.VMStateStopped},
		{"running origin marks error", types.VMStateRunning, types.VMStateError},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			id := "vm-fail-" + string(tt.origin)
			seedVMRecord(t, b, id, 1, 512, 1024, true)
			setVMState(t, b, id, tt.origin)

			b.failRestore(t.Context(), id, tt.origin)

			rec := recordOf(t, b, id)
			if rec.State != tt.want {
				t.Errorf("state %s, want %s", rec.State, tt.want)
			}
		})
	}
}

func TestDirectRestoreFailureKeepsOriginContract(t *testing.T) {
	failAfterExtract := func(spec *RestoreSpec) {
		spec.AfterExtract = func(context.Context, string, *types.VMConfig, *VMRecord) (*types.VM, error) {
			return nil, errors.New("launch boom")
		}
	}
	failPopulate := func(spec *RestoreSpec) {
		spec.CloneFiles = func(string, string) error { return errors.New("populate boom") }
	}
	tests := []struct {
		name   string
		origin types.VMState
		fail   func(*RestoreSpec)
		want   types.VMState
	}{
		{"stopped origin survives a post-populate failure", types.VMStateStopped, failAfterExtract, types.VMStateStopped},
		{"running origin marks error on a post-populate failure", types.VMStateRunning, failAfterExtract, types.VMStateError},
		{"partial populate quarantines even a stopped origin", types.VMStateStopped, failPopulate, types.VMStateError},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			b, _ := newMeteringTestBackend(t)
			const id = "vm-direct-fail"
			seedVMRecord(t, b, id, 1, 512, 1024, true)
			runDir := t.TempDir()
			if err := b.UpdateRecord(t.Context(), id, func(r *VMRecord) error {
				r.State = tt.origin
				r.RunDir = runDir
				return nil
			}); err != nil {
				t.Fatalf("seed state: %v", err)
			}

			spec := RestoreSpec{
				VMCfg:      &types.VMConfig{CPU: 1, Memory: 512, Storage: 1024},
				Preflight:  func(string, *VMRecord) error { return nil },
				Kill:       func(context.Context, string, *VMRecord) error { return nil },
				Clean:      func(string) error { return nil },
				CloneFiles: func(string, string) error { return nil },
			}
			tt.fail(&spec)
			if _, err := b.DirectRestoreSequence(t.Context(), id, spec, t.TempDir()); err == nil {
				t.Fatal("expected restore failure")
			}
			rec := recordOf(t, b, id)
			if rec.State != tt.want {
				t.Errorf("state %s, want %s", rec.State, tt.want)
			}
		})
	}
}

func TestRunningRestoreFailureSchedulesNetworkConvergence(t *testing.T) {
	b, _ := newMeteringTestBackend(t)
	ctx := t.Context()
	const id = "vm-restore-network-fail"
	seedRunningVM(t, b, id, 1, 1<<30, 10<<30)
	runDir := shortTempDir(t)
	if err := b.UpdateRecord(ctx, id, func(r *VMRecord) error {
		r.RunDir = runDir
		r.NetSetup = types.NetSetup{
			NetBackend:     types.BackendCNI,
			NetworkConfigs: []*types.NetworkConfig{{}},
		}
		return nil
	}); err != nil {
		t.Fatalf("seed network: %v", err)
	}
	quiesced := countQuiesces(b)

	_, err := b.DirectRestoreSequence(ctx, id, RestoreSpec{
		VMCfg:      &types.VMConfig{CPU: 1, Memory: 1 << 30, Storage: 10 << 30},
		Preflight:  func(string, *VMRecord) error { return nil },
		Kill:       func(context.Context, string, *VMRecord) error { return nil },
		Clean:      func(string) error { return nil },
		CloneFiles: func(string, string) error { return nil },
		AfterExtract: func(context.Context, string, *types.VMConfig, *VMRecord) (*types.VM, error) {
			return nil, errors.New("launch boom")
		},
	}, t.TempDir())
	if err == nil {
		t.Fatal("expected restore failure")
	}
	rec := recordOf(t, b, id)
	if rec.State != types.VMStateError || !rec.QuiescePending {
		t.Fatalf("state = %s, pending = %v; want error/true", rec.State, rec.QuiescePending)
	}
	if err := b.ConvergeDead(ctx, id, rec.TransitionGeneration, timeNow()); err != nil {
		t.Fatalf("ConvergeDead: %v", err)
	}
	after := recordOf(t, b, id)
	if *quiesced != 1 || after.QuiescePending {
		t.Fatalf("quiesced = %d, pending = %v; want 1/false", *quiesced, after.QuiescePending)
	}
}

func TestRestoreHasAQuiescePendingBeforeTheVMM(t *testing.T) {
	tests := []struct {
		name           string
		origin         types.VMState
		pendingInApply bool
	}{
		{"running origin", types.VMStateRunning, true},
		{"stopped origin", types.VMStateStopped, false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			b, _ := newMeteringTestBackend(t)
			ctx := t.Context()
			const id = "vm-restore-window"
			seedRunningVM(t, b, id, 1, 1<<30, 10<<30)
			if err := b.UpdateRecord(ctx, id, func(r *VMRecord) error {
				r.RunDir = shortTempDir(t)
				r.NetSetup = types.NetSetup{
					NetBackend:     types.BackendCNI,
					NetworkConfigs: []*types.NetworkConfig{{}},
				}
				if tt.origin == types.VMStateStopped {
					r.State = tt.origin
					r.StoppedAt = new(timeNow())
				}
				return nil
			}); err != nil {
				t.Fatalf("seed network: %v", err)
			}
			pending := func() bool { return recordOf(t, b, id).QuiescePending }
			recovered := false
			b.SetNetwork(stubNetwork{recover: func(context.Context, *types.VM) error {
				recovered = true
				if got := pending(); got != tt.pendingInApply {
					t.Errorf("pending during network recovery = %v, want %v", got, tt.pendingInApply)
				}
				return nil
			}})

			_, err := b.DirectRestoreSequence(ctx, id, RestoreSpec{
				VMCfg:     &types.VMConfig{CPU: 1, Memory: 1 << 30, Storage: 10 << 30},
				Preflight: func(string, *VMRecord) error { return nil },
				Kill:      func(context.Context, string, *VMRecord) error { return nil },
				Clean:     func(string) error { return nil },
				CloneFiles: func(string, string) error {
					if got := pending(); got != tt.pendingInApply {
						t.Errorf("pending during populate = %v, want %v", got, tt.pendingInApply)
					}
					return nil
				},
				AfterExtract: func(context.Context, string, *types.VMConfig, *VMRecord) (*types.VM, error) {
					if !pending() {
						t.Error("a kill before the VMM runs leaves no quiesce pending")
					}
					return nil, errors.New("stop after the window")
				},
			}, t.TempDir())
			if err == nil {
				t.Fatal("expected the AfterExtract failure")
			}
			if !recovered {
				t.Error("the restore never recovered the network")
			}
		})
	}
}

func TestRestorePartialMergeQuarantinesEvenStoppedOrigin(t *testing.T) {
	b, _ := newMeteringTestBackend(t)
	const id = "vm-merge-fail"
	runDir := seedStoppedVMWithDirs(t, b, id)

	if err := os.MkdirAll(filepath.Join(runDir, "b"), 0o750); err != nil {
		t.Fatalf("setup: %v", err)
	}
	spec := RestoreSpec{
		VMCfg:     &types.VMConfig{CPU: 1, Memory: 512, Storage: 1024},
		Preflight: func(string, *VMRecord) error { return nil },
		Kill:      func(context.Context, string, *VMRecord) error { return nil },
		Clean:     func(string) error { return nil },
		AfterExtract: func(context.Context, string, *types.VMConfig, *VMRecord) (*types.VM, error) {
			t.Fatal("AfterExtract must not run after a failed merge")
			return nil, nil
		},
	}
	if _, err := b.RestoreSequence(t.Context(), id, spec, tarWithFiles(t, "a", "b")); err == nil {
		t.Fatal("expected merge failure")
	}
	rec := recordOf(t, b, id)
	if rec.State != types.VMStateError {
		t.Errorf("state %s, want error (mixed run dir must quarantine)", rec.State)
	}
	if _, err := os.Stat(filepath.Join(runDir, "a")); err != nil {
		t.Errorf("merge was not partial: %v", err)
	}
}

func TestRestorableStates(t *testing.T) {
	b, _ := newMeteringTestBackend(t)
	tests := []struct {
		name    string
		state   types.VMState
		wantErr string
	}{
		{"running restorable", types.VMStateRunning, ""},
		{"stopped restorable (hibernate resume)", types.VMStateStopped, ""},
		{"error restorable (crashed-restore recovery path)", types.VMStateError, ""},
		{"creating rejected", types.VMStateCreating, "cannot be restored"},
		{"created rejected", types.VMStateCreated, "cannot be restored"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			id := "vm-" + string(tt.state)
			seedVMRecord(t, b, id, 1, 512, 1024, true)
			setVMState(t, b, id, tt.state)

			rec := recordOf(t, b, id)
			err := restorableState(id, rec)
			if tt.wantErr == "" {
				if err != nil {
					t.Fatalf("restorableState: %v", err)
				}
				return
			}
			if !errors.Is(err, ErrStateConflict) || !strings.Contains(err.Error(), tt.wantErr) {
				t.Errorf("got %v, want %q", err, tt.wantErr)
			}
		})
	}
}

func TestKillForRestoreFailureKeepsOriginContract(t *testing.T) {
	tests := []struct {
		name   string
		origin types.VMState
		want   types.VMState
	}{
		{"stopped origin stays restorable (hibernate wake)", types.VMStateStopped, types.VMStateStopped},
		{"running origin marks error", types.VMStateRunning, types.VMStateError},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			b, id := newHibernateTestVM(t)
			setVMState(t, b, id, tt.origin)
			rec := recordOf(t, b, id)

			b.Terminate = func(context.Context, string, int) error { return errors.New("kill refused") }
			killErr := b.KillForRestore(t.Context(), id, rec)
			if killErr == nil || !strings.Contains(killErr.Error(), "stop running VM") {
				t.Fatalf("KillForRestore: %v, want stop running VM error", killErr)
			}

			got := recordOf(t, b, id)
			if got.State != tt.want {
				t.Errorf("state %s, want %s", got.State, tt.want)
			}
		})
	}
}

func TestPrepareRestoreRejectsCorruptRecord(t *testing.T) {
	tests := []struct {
		name    string
		mutate  func(*VMRecord)
		wantErr string
	}{
		{"nil storage config", func(r *VMRecord) { r.StorageConfigs = []*types.StorageConfig{nil} }, "storage invariants violated"},
		{"nil network config", func(r *VMRecord) {
			r.StorageConfigs = nil
			r.NetworkConfigs = []*types.NetworkConfig{nil}
		}, "network invariants violated"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			b, _ := newMeteringTestBackend(t)
			ctx := t.Context()
			const id = "vm-corrupt"
			seedStoppedVMWithDirs(t, b, id)
			if err := b.UpdateRecord(ctx, id, func(r *VMRecord) error {
				tt.mutate(r)
				return nil
			}); err != nil {
				t.Fatalf("seed: %v", err)
			}
			_, _, unlock, err := b.prepareRestore(ctx, id, &types.VMConfig{})
			if unlock != nil {
				unlock()
			}
			if err == nil || !strings.Contains(err.Error(), tt.wantErr) {
				t.Fatalf("err = %v, want %q", err, tt.wantErr)
			}
		})
	}
}

func TestRestoreCleanFailureQuarantines(t *testing.T) {
	b, _ := newMeteringTestBackend(t)
	const id = "vm-sweep-fail"
	seedStoppedVMWithDirs(t, b, id)

	spec := RestoreSpec{
		VMCfg:     &types.VMConfig{CPU: 1, Memory: 512, Storage: 1024},
		Preflight: func(string, *VMRecord) error { return nil },
		Kill:      func(context.Context, string, *VMRecord) error { return nil },
		Clean:     func(string) error { return errors.New("sweep boom") },
		AfterExtract: func(context.Context, string, *types.VMConfig, *VMRecord) (*types.VM, error) {
			t.Fatal("AfterExtract must not run after a failed sweep")
			return nil, nil
		},
	}
	if _, err := b.RestoreSequence(t.Context(), id, spec, tarWithFiles(t, "a")); err == nil {
		t.Fatal("expected sweep failure")
	}
	rec := recordOf(t, b, id)
	if rec.Quarantine == "" || rec.State != types.VMStateError {
		t.Errorf("partial cleanup must quarantine even a stopped origin: quarantine=%q state=%s", rec.Quarantine, rec.State)
	}
	if _, statErr := os.Stat(filepath.Join(rec.RunDir, restoreDirtyName)); statErr != nil {
		t.Error("the restore-dirty tombstone must survive a failed destructive phase")
	}
}

func TestRestoreRejectsDifferentImageBeforeStagingOrKill(t *testing.T) {
	preflightErr := errors.New("preflight reached")
	for _, imageType := range []string{types.ImageTypeCloudImg, types.ImageTypeOCI} {
		for _, direct := range []bool{false, true} {
			for _, tt := range []struct {
				name          string
				image         string
				digest        string
				backend       string
				wantPreflight bool
			}{
				{name: "same image under another name", image: "alias", digest: "sha256:a", backend: imageType, wantPreflight: true},
				{name: "another base image", image: "alias", digest: "sha256:b", backend: imageType},
				{name: "digestless envelope of another ref", image: "alias", backend: imageType},
				{name: "digestless envelope of the same ref", image: "original", backend: imageType, wantPreflight: true},
				{name: "another backend", image: "alias", digest: "sha256:a", backend: "other"},
			} {
				t.Run(fmt.Sprintf("%s/direct=%v/%s", imageType, direct, tt.name), func(t *testing.T) {
					b, _ := newMeteringTestBackend(t)
					const id = "restore-image"
					runDir := seedStoppedVMWithDirs(t, b, id)
					if err := b.UpdateRecord(t.Context(), id, func(r *VMRecord) error {
						r.Config.Image, r.Config.ImageDigest, r.Config.ImageType = "original", "sha256:a", imageType
						return nil
					}); err != nil {
						t.Fatal(err)
					}
					cfg := &types.VMConfig{CPU: 1, Memory: 512, Storage: 1024, Image: tt.image, ImageDigest: tt.digest, ImageType: tt.backend}
					called := false
					preflight := func(string, *VMRecord) error { called = true; return preflightErr }
					kill := func(context.Context, string, *VMRecord) error {
						t.Fatal("image validation must precede kill")
						return nil
					}
					var err error
					if direct {
						_, err = b.DirectRestoreSequence(t.Context(), id, RestoreSpec{VMCfg: cfg, Preflight: preflight, Kill: kill}, t.TempDir())
					} else {
						_, err = b.RestoreSequence(t.Context(), id, RestoreSpec{VMCfg: cfg, Preflight: preflight, Kill: kill}, tarWithFiles(t, "snapshot"))
					}
					if called != tt.wantPreflight {
						t.Fatalf("preflight called=%v, want %v", called, tt.wantPreflight)
					}
					if tt.wantPreflight {
						if !errors.Is(err, preflightErr) {
							t.Fatalf("restore = %v, want preflight error", err)
						}
					} else if !errors.Is(err, utils.ErrInvalid) || !strings.Contains(err.Error(), "snapshot base image differs") {
						t.Fatalf("restore = %v, want base-image refusal", err)
					}
					after := recordOf(t, b, id)
					if after.State != types.VMStateStopped || after.Config.ImageDigest != "sha256:a" {
						t.Errorf("target changed: state=%s image=%s", after.State, after.Config.ImageDigest)
					}
					if _, err := os.Stat(filepath.Join(runDir, restoreDirtyName)); !errors.Is(err, os.ErrNotExist) {
						t.Errorf("destructive restore marker created: %v", err)
					}
				})
			}
		}
	}
}

func TestRestoreStopsWhenTheStopAfterTheKillDoesNotCommit(t *testing.T) {
	b, ledger := newMeteringTestBackend(t)
	seedRunningVM(t, b, "vm1", 2, 2<<30, 20<<30)
	store := &failOnceStore{Store: b.Meta}
	b.Meta = store
	spec := RestoreSpec{
		VMCfg:            &types.VMConfig{CPU: 4, Memory: 4 << 30, Storage: 30 << 30},
		SourceSnapshotID: "snap-src",
		Preflight:        func(string, *VMRecord) error { return nil },
		Kill: func(context.Context, string, *VMRecord) error {
			store.fail.Store(true)
			return nil
		},
		Clean: func(string) error { return nil },
		CloneFiles: func(string, string) error {
			t.Error("the run dir was repopulated although the stop did not commit")
			return errors.New("stop here")
		},
		AfterExtract: func(context.Context, string, *types.VMConfig, *VMRecord) (*types.VM, error) {
			t.Error("the VMM was relaunched although the stop did not commit")
			return nil, errors.New("stop here")
		},
	}

	if _, err := b.DirectRestoreSequence(t.Context(), "vm1", spec, t.TempDir()); err == nil {
		t.Fatal("restore went on after its stop failed to commit")
	}

	rec := recordOf(t, b, "vm1")
	if !hasOpenComputeInterval(rec) || len(ledger.Entries()) != 0 {
		t.Errorf("record open=%v, ledger %+v; want the interval still open and nothing emitted, so a retry closes it once", hasOpenComputeInterval(rec), ledger.Entries())
	}
	if _, err := os.Stat(filepath.Join(rec.RunDir, restoreDirtyName)); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("restore-dirty marker: %v, want none", err)
	}
}

func TestPrepareRestoreTakesTheKnobsFromTheLockedRecord(t *testing.T) {
	b, _ := newMeteringTestBackend(t)
	const id = "vm-restore-knobs"
	seedStoppedVMWithDirs(t, b, id)
	built := recordOf(t, b, id).Config
	if err := b.UpdateRecord(t.Context(), id, func(r *VMRecord) error {
		r.Config.CPUWeight = 400
		return nil
	}); err != nil {
		t.Fatalf("change the weight: %v", err)
	}
	_, _, unlock, err := b.prepareRestore(t.Context(), id, &built)
	if err != nil {
		t.Fatalf("prepareRestore: %v", err)
	}
	unlock()
	if built.CPUWeight != 400 {
		t.Errorf("the restore launches and records weight %d, want the 400 committed after its config was built", built.CPUWeight)
	}
}

func tarWithFiles(t *testing.T, names ...string) io.Reader {
	t.Helper()
	var buf bytes.Buffer
	tw := tar.NewWriter(&buf)
	for _, name := range names {
		if err := tw.WriteHeader(&tar.Header{Name: name, Mode: 0o600, Size: 1}); err != nil {
			t.Fatalf("tar hdr %s: %v", name, err)
		}
		if _, err := tw.Write([]byte("y")); err != nil {
			t.Fatalf("tar body %s: %v", name, err)
		}
	}
	if err := tw.Close(); err != nil {
		t.Fatalf("tar close: %v", err)
	}
	return &buf
}

type failOnceStore struct {
	meta.Store
	fail atomic.Bool
}

func (s *failOnceStore) Update(ctx context.Context, sc meta.Scope, mode meta.CommitMode, fn meta.UpdateFunc) error {
	if s.fail.CompareAndSwap(true, false) {
		return errors.New("store busy")
	}
	return s.Store.Update(ctx, sc, mode, fn)
}
