package api

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"testing"

	"github.com/cocoonstack/cocoon/config"
	"github.com/cocoonstack/cocoon/hypervisor"
	"github.com/cocoonstack/cocoon/snapshot"
	"github.com/cocoonstack/cocoon/types"
	"github.com/cocoonstack/cocoon/utils"
)

func TestListSnapshotsKeepsOnlyTheVMsSnapshots(t *testing.T) {
	ctx := t.Context()
	conf := testConf(t)
	snapBackend, err := initSnapshot(ctx, conf)
	if err != nil {
		t.Fatalf("init snapshot: %v", err)
	}
	snapIDs := make([]string, 2)
	for i := range snapIDs {
		srcDir := filepath.Join(conf.RootDir, "capture", utils.GenerateID())
		writeFile(t, filepath.Join(srcDir, "config.json"), "{}")
		cfg := &types.SnapshotConfig{ID: utils.GenerateID(), Hypervisor: string(config.HypervisorCloudHypervisor)}
		if snapIDs[i], err = persistSnapshotDir(ctx, snapBackend, cfg, srcDir, "", ""); err != nil {
			t.Fatalf("save snapshot: %v", err)
		}
	}
	owner := reserveVM(t, conf, func(r *hypervisor.VMRecord) { r.SnapshotIDs = map[string]struct{}{snapIDs[1]: {}} })
	stranger := reserveVM(t, conf, func(r *hypervisor.VMRecord) { r.SnapshotIDs = map[string]struct{}{"gone": {}} })
	bare := reserveVM(t, conf, func(*hypervisor.VMRecord) {})

	for _, tt := range []struct {
		vmRef string
		want  []string
	}{
		{vmRef: "", want: snapIDs},
		{vmRef: owner, want: snapIDs[1:]},
		{vmRef: stranger},
		{vmRef: bare},
	} {
		got, err := ListSnapshots(ctx, conf, tt.vmRef)
		if err != nil {
			t.Fatalf("ListSnapshots(%q): %v", tt.vmRef, err)
		}
		gotIDs := make([]string, 0, len(got))
		for _, s := range got {
			gotIDs = append(gotIDs, s.ID)
		}
		slices.Sort(gotIDs)
		if !slices.Equal(gotIDs, slices.Sorted(slices.Values(tt.want))) {
			t.Errorf("ListSnapshots(%q) = %v, want %v", tt.vmRef, gotIDs, tt.want)
		}
	}

	if _, err := ListSnapshots(ctx, conf, "ghost"); err == nil || err.Error() != "vm ghost: vm not found" {
		t.Errorf("ListSnapshots(ghost) = %v, want the VM lookup error as is", err)
	}
}

func TestSnapshotByIDTakesOnlyAFullID(t *testing.T) {
	ctx := t.Context()
	conf := testConf(t)
	snapBackend, err := initSnapshot(ctx, conf)
	if err != nil {
		t.Fatalf("init snapshot: %v", err)
	}
	srcDir := filepath.Join(conf.RootDir, "capture", utils.GenerateID())
	writeFile(t, filepath.Join(srcDir, "config.json"), "{}")
	cfg := &types.SnapshotConfig{ID: utils.GenerateID(), Hypervisor: string(config.HypervisorCloudHypervisor)}
	id, err := persistSnapshotDir(ctx, snapBackend, cfg, srcDir, "named", "")
	if err != nil {
		t.Fatalf("save snapshot: %v", err)
	}
	if snap, err := SnapshotByID(ctx, conf, id); err != nil || snap.ID != id {
		t.Fatalf("SnapshotByID(id) = %v, %v", snap, err)
	}
	for _, ref := range []string{"named", id[:8]} {
		if _, err := SnapshotByID(ctx, conf, ref); !errors.Is(err, snapshot.ErrNotFound) {
			t.Errorf("SnapshotByID(%q) = %v, want ErrNotFound", ref, err)
		}
	}
}

func TestSavedSnapshotReadsAfterACancel(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	_, err := SavedSnapshot(ctx, testConf(t), "ghost")
	if !errors.Is(err, snapshot.ErrNotFound) || errors.Is(err, context.Canceled) {
		t.Fatalf("err = %v, want a not-found read that ignored the cancel", err)
	}
}

func TestPersistSnapshotDirCleansCaptureOnDirectError(t *testing.T) {
	srcDir := t.TempDir()
	if _, err := persistSnapshotDir(t.Context(), directErrSnap{}, &types.SnapshotConfig{}, srcDir, "s", ""); err == nil {
		t.Fatal("want error from a failed direct save")
	}
	if _, err := os.Stat(srcDir); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("capture dir survived a failed direct save: %v", err)
	}
}

func TestCheckSnapshotNameMarksATakenName(t *testing.T) {
	err := checkSnapshotName(t.Context(), heldNameSnap{}, "nightly")
	if want := `snapshot name "nightly" already exists (held by snap1)`; !errors.Is(err, snapshot.ErrExists) || err.Error() != want {
		t.Fatalf("checkSnapshotName = %v, want ErrExists with %q", err, want)
	}
}

// directErrSnap fails CreateFromDir; any other call panics on the nil embedded Snapshot.
type directErrSnap struct {
	snapshot.Snapshot
}

func (directErrSnap) CreateFromDir(context.Context, *types.SnapshotConfig, string) (string, bool, error) {
	return "", false, errors.New("disk full")
}

type heldNameSnap struct {
	snapshot.Snapshot
}

func (heldNameSnap) NameOwner(context.Context, string) (string, bool, error) {
	return "snap1", true, nil
}
