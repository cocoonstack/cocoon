// Package hypervisor defines the VM lifecycle interface and the backend logic that Cloud Hypervisor and Firecracker share.
package hypervisor

import (
	"context"
	"errors"
	"io"

	"github.com/cocoonstack/cocoon/extend/balloon"
	"github.com/cocoonstack/cocoon/extend/disk"
	"github.com/cocoonstack/cocoon/extend/fs"
	"github.com/cocoonstack/cocoon/extend/netresize"
	"github.com/cocoonstack/cocoon/extend/vfio"
	"github.com/cocoonstack/cocoon/gc"
	"github.com/cocoonstack/cocoon/types"
)

var (
	ErrNotFound      = errors.New("vm not found")
	ErrNotRunning    = errors.New("vm not running")
	ErrAmbiguous     = errors.New("vm ref resolves to multiple backends")
	ErrExists        = errors.New("vm already exists")
	ErrStateConflict = errors.New("vm state does not allow the operation")

	ErrHotAttached    = errors.New("detach before snapshot or hibernate")
	ErrAttachConflict = errors.New("conflicts with an existing attachment")
	ErrNotAttached    = errors.New("not attached")

	ErrMigrateUnsupported = errors.New("backend does not support live migration")
)

type PersistFunc func(cfg *types.SnapshotConfig, srcDir string) error

type RunningViewer interface {
	RunningView(ctx context.Context, ref string) (*RunningView, error)
}

type RunningView struct {
	Fs      []fs.Attached
	Devices []vfio.Attached
	Disks   []disk.Attached
	Balloon *balloon.Status
}

// Hypervisor manages VM lifecycle.
type Hypervisor interface {
	Supervisable
	RunningViewer
	netresize.Resizer

	Create(ctx context.Context, vmID string, vmCfg *types.VMConfig, storage []*types.StorageConfig, net types.NetSetup, boot *types.BootConfig) (*types.VM, error)
	Start(ctx context.Context, refs []string) ([]string, error)
	Stop(ctx context.Context, refs []string, spec StopSpec) ([]string, error)
	Inspect(ctx context.Context, ref string) (*types.VM, error)
	List(context.Context) ([]*types.VM, error)
	Delete(ctx context.Context, refs []string, force bool) ([]string, error)
	Console(ctx context.Context, ref string) (io.ReadWriteCloser, error)
	LogPath(ctx context.Context, ref string) (string, error)
	Snapshot(ctx context.Context, ref string, persist PersistFunc) error
	Clone(ctx context.Context, vmID string, vmCfg *types.VMConfig, net types.NetSetup, snapshotConfig *types.SnapshotConfig, snapshot io.Reader) (*types.VM, error)
	Restore(ctx context.Context, vmRef string, vmCfg *types.VMConfig, snapshot io.Reader, sourceSnapshotID string) (*types.VM, error)

	// Resize sets a stopped VM's size for its next cold boot.
	Resize(ctx context.Context, ref string, spec ResizeSpec) (*types.VM, error)

	// SetCPUWeight sets a VM's cgroup cpu.weight in its record and, when it has one, its live scope; zero restores the default.
	SetCPUWeight(ctx context.Context, ref string, weight int) (*types.VM, error)

	// DirectClone and DirectRestore read a local snapshot directory.
	DirectClone(ctx context.Context, vmID string, vmCfg *types.VMConfig, net types.NetSetup, snapshotConfig *types.SnapshotConfig, srcDir string) (*types.VM, error)
	DirectRestore(ctx context.Context, vmRef string, vmCfg *types.VMConfig, srcDir, sourceSnapshotID string) (*types.VM, error)

	// PrereserveVM pre-claims a VM ID before host resources are provisioned, so GC never sees an ownerless TAP/netns.
	PrereserveVM(ctx context.Context, id string, vmCfg *types.VMConfig, blobIDs map[string]struct{}) error
	RollbackCreate(ctx context.Context, id, name string)
	LockVMOps(ctx context.Context, vmID string) (func(), error)

	// Hibernate captures, persists and terminates in one pause window; persist consumes srcDir and returns only once the snapshot is durable.
	Hibernate(ctx context.Context, ref string, persist PersistFunc) error

	PinnedBlobIDs(context.Context) (map[string]struct{}, error)

	RegisterGC(*gc.Orchestrator)
}
