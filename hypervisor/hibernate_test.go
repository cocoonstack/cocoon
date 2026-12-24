package hypervisor

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/cocoonstack/cocoon/meta"
	"github.com/cocoonstack/cocoon/snapshot"
	"github.com/cocoonstack/cocoon/types"
	"github.com/cocoonstack/cocoon/utils"
)

func TestHibernateSequencePersistFailureResumesAndRollsBack(t *testing.T) {
	b, id := newHibernateTestVM(t)
	calls := &hibernateCalls{}

	err := b.HibernateSequence(t.Context(), id, hibernateStubSpec(b, calls), func(_ *types.SnapshotConfig, _ string) error {
		return errors.New("store full")
	})
	if err == nil || !strings.Contains(err.Error(), "persist snapshot") {
		t.Fatalf("HibernateSequence: %v, want persist snapshot error", err)
	}
	if !calls.resumed {
		t.Error("VM was not resumed after persist failure")
	}
	if calls.terminated {
		t.Error("VMM was terminated despite persist failure")
	}

	rec := recordOf(t, b, id)
	if rec.State != types.VMStateRunning {
		t.Errorf("state %s, want running", rec.State)
	}
	if len(rec.SnapshotIDs) != 0 {
		t.Errorf("snapshot ids not rolled back: %v", rec.SnapshotIDs)
	}
}

func TestHibernateSequenceSuccess(t *testing.T) {
	b, id := newHibernateTestVM(t)
	calls := &hibernateCalls{}

	var gotCfg *types.SnapshotConfig
	err := b.HibernateSequence(t.Context(), id, hibernateStubSpec(b, calls), func(cfg *types.SnapshotConfig, srcDir string) error {
		gotCfg = cfg
		if _, statErr := os.Stat(srcDir); statErr != nil {
			return statErr
		}
		return os.RemoveAll(srcDir)
	})
	if err != nil {
		t.Fatalf("HibernateSequence: %v", err)
	}
	if !calls.terminated {
		t.Error("VMM was not terminated")
	}
	if calls.resumed {
		t.Error("VM was resumed on the success path")
	}
	if gotCfg == nil || gotCfg.ID == "" {
		t.Fatalf("persist got cfg %+v, want a snapshot id", gotCfg)
	}

	rec := recordOf(t, b, id)
	if rec.State != types.VMStateStopped {
		t.Errorf("state %s, want stopped", rec.State)
	}
	if _, ok := rec.SnapshotIDs[gotCfg.ID]; !ok {
		t.Errorf("snapshot id %s not recorded: %v", gotCfg.ID, rec.SnapshotIDs)
	}
}

func TestHibernateSequenceTerminateFailureMarksError(t *testing.T) {
	b, id := newHibernateTestVM(t)
	calls := &hibernateCalls{}

	spec := hibernateStubSpec(b, calls)
	b.Terminate = func(context.Context, string, int) error { return errors.New("kill refused") }
	var snapID string
	err := b.HibernateSequence(t.Context(), id, spec, func(cfg *types.SnapshotConfig, srcDir string) error {
		snapID = cfg.ID
		return os.RemoveAll(srcDir)
	})
	if err == nil || !strings.Contains(err.Error(), "terminate") || !strings.Contains(err.Error(), snapID) {
		t.Fatalf("HibernateSequence: %v, want a terminate error that names snapshot %s", err, snapID)
	}
	if calls.resumed {
		t.Error("VM was resumed after the snapshot was already persisted")
	}

	rec := recordOf(t, b, id)
	if rec.State != types.VMStateError {
		t.Errorf("state %s, want error", rec.State)
	}
	if len(rec.SnapshotIDs) != 1 {
		t.Errorf("persisted snapshot id missing from record: %v", rec.SnapshotIDs)
	}
}

func TestHibernateSequenceQuiescesWhenTheStoppedFlipFails(t *testing.T) {
	b, id := newHibernateTestVM(t)
	seedCNINetSetup(t, b, id)
	quiesced := countQuiesces(b)
	store := b.Meta
	spec := hibernateStubSpec(b, &hibernateCalls{})
	b.Terminate = func(context.Context, string, int) error {
		b.Meta = busyStore{store}
		return nil
	}

	var snapID string
	err := b.HibernateSequence(t.Context(), id, spec, func(cfg *types.SnapshotConfig, srcDir string) error {
		snapID = cfg.ID
		return os.RemoveAll(srcDir)
	})
	b.Meta = store
	if err == nil || !strings.Contains(err.Error(), "mark stopped") || !strings.Contains(err.Error(), snapID) {
		t.Fatalf("HibernateSequence = %v, want the failed flip reported with snapshot %s", err, snapID)
	}
	if *quiesced != 1 {
		t.Fatalf("quiesced = %d, want 1 after the stopped flip failed", *quiesced)
	}
}

func TestSnapshotSequencePersistsUnderTheOpsLock(t *testing.T) {
	b, id := newHibernateTestVM(t)
	spec := hibernateStubSpec(b, &hibernateCalls{})

	err := b.SnapshotSequence(t.Context(), id, spec, func(_ *types.SnapshotConfig, srcDir string) error {
		if _, ok, lockErr := b.TryLockVMOps(t.Context(), id); lockErr != nil || ok {
			t.Errorf("ops lock free during persist (err=%v): a vm rm could empty %s", lockErr, srcDir)
		}
		return os.RemoveAll(srcDir)
	})
	if err != nil {
		t.Fatalf("SnapshotSequence: %v", err)
	}
}

func TestSnapshotSequencePersistFailureRollsBackTheRecord(t *testing.T) {
	b, id := newHibernateTestVM(t)
	spec := hibernateStubSpec(b, &hibernateCalls{})

	err := b.SnapshotSequence(t.Context(), id, spec, func(*types.SnapshotConfig, string) error {
		return errors.New("store full")
	})
	if err == nil || !strings.Contains(err.Error(), "persist snapshot") {
		t.Fatalf("SnapshotSequence = %v, want the persist failure", err)
	}
	if rec := recordOf(t, b, id); len(rec.SnapshotIDs) != 0 {
		t.Fatalf("snapshot ids = %v, want the failed capture unrecorded", rec.SnapshotIDs)
	}
}

func TestCaptureSequencesResumeWithTheDumpTimeoutAndReportFailure(t *testing.T) {
	captureErr, resumeErr := errors.New("dump canceled"), errors.New("api gone")
	failedCapture := func(*VMRecord, *http.Client, string) error { return captureErr }
	var resumeTimeout time.Duration
	failedResume := func(_ *VMRecord, hc *http.Client) error {
		resumeTimeout = hc.Timeout
		return resumeErr
	}

	t.Run("hibernate", func(t *testing.T) {
		b, id := newHibernateTestVM(t)
		spec := hibernateStubSpec(b, &hibernateCalls{})
		spec.Capture, spec.Resume = failedCapture, failedResume
		err := b.HibernateSequence(t.Context(), id, spec, func(*types.SnapshotConfig, string) error { return nil })
		if !errors.Is(err, captureErr) || !errors.Is(err, resumeErr) {
			t.Errorf("err = %v, want both the capture and the resume failure", err)
		}
		if resumeTimeout != VMMemTransferTimeout {
			t.Errorf("resume timeout = %v, want %v", resumeTimeout, VMMemTransferTimeout)
		}
	})
	t.Run("snapshot capture failed", func(t *testing.T) {
		b, id := newHibernateTestVM(t)
		spec := hibernateStubSpec(b, &hibernateCalls{})
		spec.Capture, spec.Resume = failedCapture, failedResume
		err := b.SnapshotSequence(t.Context(), id, spec, func(*types.SnapshotConfig, string) error { return nil })
		if !errors.Is(err, captureErr) || !errors.Is(err, resumeErr) {
			t.Errorf("err = %v, want both the capture and the resume failure", err)
		}
		if resumeTimeout != VMMemTransferTimeout {
			t.Errorf("resume timeout = %v, want %v", resumeTimeout, VMMemTransferTimeout)
		}
	})
	t.Run("snapshot captured", func(t *testing.T) {
		b, id := newHibernateTestVM(t)
		spec := hibernateStubSpec(b, &hibernateCalls{})
		spec.Resume = failedResume
		err := b.SnapshotSequence(t.Context(), id, spec, func(*types.SnapshotConfig, string) error { return nil })
		if !errors.Is(err, resumeErr) {
			t.Errorf("err = %v, want the resume failure", err)
		}
	})
}

func TestCaptureSequencesRemoveTheCaptureDir(t *testing.T) {
	sequences := map[string]func(*Backend, context.Context, string, SnapshotSpec, PersistFunc) error{
		"save":      (*Backend).SnapshotSequence,
		"hibernate": (*Backend).HibernateSequence,
	}
	for name, sequence := range sequences {
		for _, persistErr := range []error{nil, errors.New("store full")} {
			t.Run(fmt.Sprintf("%s, persist %v", name, persistErr), func(t *testing.T) {
				b, id := newHibernateTestVM(t)
				var captured string
				err := sequence(b, t.Context(), id, hibernateStubSpec(b, &hibernateCalls{}), func(_ *types.SnapshotConfig, srcDir string) error {
					captured = srcDir
					return persistErr
				})
				if !errors.Is(err, persistErr) {
					t.Fatalf("got %v, want %v", err, persistErr)
				}
				if _, statErr := os.Stat(captured); captured == "" || !errors.Is(statErr, os.ErrNotExist) {
					t.Errorf("capture dir %q is left behind: %v", captured, statErr)
				}
			})
		}
	}
}

type hibernateCalls struct {
	resumed    bool
	terminated bool
}

func newHibernateTestVM(t *testing.T) (*Backend, string) {
	t.Helper()
	b, _ := newMeteringTestBackend(t)
	const id = "vm-hibernate-test"
	seedVMRecord(t, b, id, 1, 512, 1024, true)
	setVMState(t, b, id, types.VMStateRunning)
	runDir := recordOf(t, b, id).RunDir

	sock := SocketPath(runDir)
	if err := os.WriteFile(sock, nil, 0o600); err != nil {
		t.Fatalf("touch sock: %v", err)
	}
	cmd := startFakeVMM(t, b.Conf.BinaryName(), sock)
	reapOnCleanup(t, cmd)

	if err := os.WriteFile(b.PIDFilePath(runDir), []byte(strconv.Itoa(cmd.Process.Pid)), 0o600); err != nil {
		t.Fatalf("write pidfile: %v", err)
	}
	return b, id
}

func startFakeVMM(t *testing.T, argv0, sock string) *exec.Cmd {
	t.Helper()
	cmd := exec.Command("bash", "-c", fmt.Sprintf("exec -a %s tail -f /dev/null %q", argv0, sock))
	if err := cmd.Start(); err != nil {
		t.Fatalf("start fake VMM: %v", err)
	}
	t.Cleanup(func() {
		_ = cmd.Process.Kill()
		_ = cmd.Wait()
	})
	if err := utils.WaitFor(t.Context(), 5*time.Second, time.Millisecond, func() (bool, error) {
		return utils.VerifyProcessCmdline(cmd.Process.Pid, sock), nil
	}); err != nil {
		t.Fatalf("fake VMM never execed: %v", err)
	}
	return cmd
}

func reapOnCleanup(t *testing.T, cmd *exec.Cmd) <-chan struct{} {
	t.Helper()
	done := make(chan struct{})
	go func() {
		_ = cmd.Wait()
		close(done)
	}()
	t.Cleanup(func() {
		_ = cmd.Process.Kill()
		<-done
	})
	return done
}

func hibernateStubSpec(b *Backend, calls *hibernateCalls) SnapshotSpec {
	b.Terminate = func(context.Context, string, int) error { calls.terminated = true; return nil }
	return SnapshotSpec{
		Pause:  func(*VMRecord, *http.Client) error { return nil },
		Resume: func(*VMRecord, *http.Client) error { calls.resumed = true; return nil },
		Capture: func(_ *VMRecord, _ *http.Client, tmpDir string) error {
			return os.WriteFile(filepath.Join(tmpDir, "mem"), []byte("x"), 0o600)
		},
		BuildMeta: func(*VMRecord, string) (*snapshot.SnapshotMeta, error) { return &snapshot.SnapshotMeta{}, nil },
	}
}

type busyStore struct{ meta.Store }

func (busyStore) Update(context.Context, meta.Scope, meta.CommitMode, meta.UpdateFunc) error {
	return meta.ErrBusy
}
