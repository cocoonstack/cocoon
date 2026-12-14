package core

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"strings"
	"testing"

	"github.com/spf13/cobra"

	"github.com/cocoonstack/cocoon/cmd/cliutil/clitest"
	imagebackend "github.com/cocoonstack/cocoon/images"
	"github.com/cocoonstack/cocoon/snapshot"
	"github.com/cocoonstack/cocoon/types"
)

func TestSanitizeVMName(t *testing.T) {
	tests := []struct {
		input string
		want  string
	}{
		{"ubuntu:24.04", "cocoon-ubuntu-24.04"},
		{"ghcr.io/foo/ubuntu:24.04", "cocoon-foo-ubuntu-24.04"},
		{"localhost:5000/myimg:latest", "cocoon-myimg"},
		{"library/nginx:1.25", "cocoon-nginx-1.25"},

		{"ghcr.io/ns/img@sha256:e3b0c44298fc1c149afbf4c8996fb92427ae41e4649b934ca495991b7852b855", "cocoon-ns-img"},
		{"ubuntu@sha256:e3b0c44298fc1c149afbf4c8996fb92427ae41e4649b934ca495991b7852b855", "cocoon-ubuntu"},

		{"ghcr.io/org/repo", "cocoon-org-repo"},
		{"alpine", "cocoon-alpine"},
	}
	for _, tt := range tests {
		t.Run(tt.input, func(t *testing.T) {
			got := sanitizeVMName(tt.input)
			if got != tt.want {
				t.Errorf("sanitizeVMName(%q) = %q, want %q", tt.input, got, tt.want)
			}
		})
	}
}

func TestSanitizeVMName_Truncation(t *testing.T) {
	long := "ghcr.io/" + strings.Repeat("a", 80) + ":latest"
	got := sanitizeVMName(long)
	if len(got) > 63 {
		t.Errorf("name too long (%d chars): %q", len(got), got)
	}
}

func TestNormalizeDataDiskSpecs(t *testing.T) {
	t.Run("auto names skip explicitly used", func(t *testing.T) {
		specs := []types.DataDiskSpec{
			{Size: 1 << 30},
			{Size: 1 << 30, Name: "data1"},
			{Size: 1 << 30},
		}
		if err := normalizeDataDiskSpecs(specs); err != nil {
			t.Fatal(err)
		}

		if specs[0].Name != "data2" {
			t.Errorf("specs[0].Name = %q, want data2", specs[0].Name)
		}
		if specs[2].Name != "data3" {
			t.Errorf("specs[2].Name = %q, want data3", specs[2].Name)
		}
	})

	t.Run("default fstype ext4 default mount /mnt/<name>", func(t *testing.T) {
		specs := []types.DataDiskSpec{{Size: 1 << 30, Name: "x"}}
		if err := normalizeDataDiskSpecs(specs); err != nil {
			t.Fatal(err)
		}
		if specs[0].FSType != "ext4" || specs[0].MountPoint != "/mnt/x" {
			t.Errorf("got %+v", specs[0])
		}
	})

	t.Run("fstype none requires empty mount", func(t *testing.T) {
		specs := []types.DataDiskSpec{
			{Size: 1 << 30, Name: "x", FSType: "none", MountPoint: "/mnt/x", MountPointSet: true},
		}
		if err := normalizeDataDiskSpecs(specs); err == nil {
			t.Error("expected error for fstype=none with mount set")
		}
	})

	t.Run("explicit empty mount kept", func(t *testing.T) {
		specs := []types.DataDiskSpec{
			{Size: 1 << 30, Name: "x", MountPointSet: true, MountPoint: ""},
		}
		if err := normalizeDataDiskSpecs(specs); err != nil {
			t.Fatal(err)
		}
		if specs[0].MountPoint != "" {
			t.Errorf("expected empty mount preserved, got %q", specs[0].MountPoint)
		}
	})

	t.Run("duplicate names rejected", func(t *testing.T) {
		specs := []types.DataDiskSpec{
			{Size: 1 << 30, Name: "dup"},
			{Size: 1 << 30, Name: "dup"},
		}
		if err := normalizeDataDiskSpecs(specs); err == nil {
			t.Error("expected duplicate-name error")
		}
	})
}

func TestPersistSnapshotDirCleansCaptureOnDirectError(t *testing.T) {
	srcDir := t.TempDir()
	if _, err := PersistSnapshotDir(t.Context(), directErrSnap{}, &types.SnapshotConfig{}, srcDir, "s", ""); err == nil {
		t.Fatal("want error from a failed direct save")
	}
	if _, err := os.Stat(srcDir); !os.IsNotExist(err) {
		t.Errorf("capture dir survived a failed direct save: %v", err)
	}
}

func TestResolveImageOwnerMarksAMissingImage(t *testing.T) {
	backends := []imagebackend.Images{&fakeImageBackend{typ: "oci"}, &fakeImageBackend{typ: "cloudimg"}}
	_, _, err := ResolveImageOwner(t.Context(), backends, "ghost")
	if want := `image "ghost": not found in any backend`; !errors.Is(err, imagebackend.ErrNotFound) || err.Error() != want {
		t.Fatalf("ResolveImageOwner = %v, want ErrNotFound with %q", err, want)
	}
}

func TestSnapshotNameFlagsMarksATakenName(t *testing.T) {
	cmd := &cobra.Command{}
	cmd.Flags().String("name", "nightly", "")
	cmd.Flags().String("description", "", "")
	_, _, err := SnapshotNameFlags(t.Context(), cmd, heldNameSnap{})
	if want := `snapshot name "nightly" already exists (held by snap1)`; !errors.Is(err, snapshot.ErrExists) || err.Error() != want {
		t.Fatalf("SnapshotNameFlags = %v, want ErrExists with %q", err, want)
	}
}

func TestOutputSavedSnapshotPrintsAfterACancel(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	var err error
	got := clitest.CaptureStdout(t, func() { err = OutputSavedSnapshot(ctx, cancelAwareSnap{}, "snap1") })
	if err != nil {
		t.Fatalf("OutputSavedSnapshot after a cancel: %v", err)
	}
	if !strings.Contains(got, `"snap1"`) {
		t.Errorf("stdout = %q, want the snapshot snap1", got)
	}
}

func TestReconcileStateClearsRuntimePathsOnStaleRunning(t *testing.T) {
	exited := exec.Command("true")
	if err := exited.Run(); err != nil {
		t.Fatalf("run true: %v", err)
	}
	vm := &types.VM{
		State:       types.VMStateRunning,
		PID:         exited.Process.Pid,
		SocketPath:  "/run/api.sock",
		VsockSocket: "/run/vsock.uds",
		ConsolePath: "/dev/pts/3",
	}
	if got, stale := ReconcileState(vm); got != types.VMStateStopped || !stale {
		t.Fatalf("ReconcileState = %q, %v; want stopped, stale", got, stale)
	}
	if vm.PID != 0 || vm.SocketPath != "" || vm.VsockSocket != "" || vm.ConsolePath != "" {
		t.Errorf("stale-running VM keeps runtime fields: pid=%d socket=%q vsock=%q console=%q",
			vm.PID, vm.SocketPath, vm.VsockSocket, vm.ConsolePath)
	}

	alive := &types.VM{State: types.VMStateRunning, PID: os.Getpid(), ConsolePath: "/dev/pts/3"}
	if got, stale := ReconcileState(alive); got != types.VMStateRunning || stale {
		t.Fatalf("ReconcileState = %q, %v; want running, live", got, stale)
	}
	if alive.ConsolePath == "" {
		t.Error("live VM lost its console path")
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

type cancelAwareSnap struct {
	snapshot.Snapshot
}

func (cancelAwareSnap) Inspect(ctx context.Context, ref string) (*types.Snapshot, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	return &types.Snapshot{ID: ref}, nil
}
