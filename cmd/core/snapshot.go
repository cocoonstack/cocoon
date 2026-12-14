package core

import (
	"context"
	"fmt"

	"github.com/projecteru2/core/log"

	"github.com/cocoonstack/cocoon/config"
	"github.com/cocoonstack/cocoon/extend/disk"
	"github.com/cocoonstack/cocoon/hypervisor"
	"github.com/cocoonstack/cocoon/snapshot"
	"github.com/cocoonstack/cocoon/types"
)

// SaveSnapshot captures a running VM and returns the snapshot's ID and the backend that holds it.
func SaveSnapshot(ctx context.Context, conf *config.Config, vmRef, name, description string) (string, snapshot.Snapshot, error) {
	return captureVM(ctx, conf, vmRef, name, description, "snapshotting", hypervisor.Hypervisor.Snapshot)
}

// HibernateVM is SaveSnapshot for a VM that stops with the capture.
func HibernateVM(ctx context.Context, conf *config.Config, vmRef, name, description string) (string, snapshot.Snapshot, error) {
	return captureVM(ctx, conf, vmRef, name, description, "hibernating", hypervisor.Hypervisor.Hibernate)
}

// AttachSnapshotDisk attaches a private copy of the COW disk of a local snapshot, or of an exported directory when fromDir is set, to a running VM.
func AttachSnapshotDisk(ctx context.Context, conf *config.Config, vmRef, fromSnapshot, fromDir string) (name, id, format string, err error) {
	_, a, err := ResolveAttacher[disk.SnapshotAttacher](ctx, conf, vmRef, "snapshot disk attach", disk.ErrUnsupportedBackend)
	if err != nil {
		return "", "", "", err
	}
	dir, cfg, release, err := openSnapshotSource(ctx, conf, fromSnapshot, fromDir)
	if err != nil {
		return "", "", "", err
	}
	defer release()
	basePath, err := cloudimgBasePath(ctx, conf, cfg.ImageBlobIDs)
	if err != nil {
		return "", "", "", err
	}
	name = disk.SnapshotName(cfg.ID)
	id, format, err = a.DiskAttachSnapshot(ctx, vmRef, disk.SnapshotSource{Dir: dir, Name: name, BlobIDs: cfg.ImageBlobIDs, BasePath: basePath})
	return name, id, format, err
}

func captureVM(ctx context.Context, conf *config.Config, vmRef, name, description, doing string, capture func(hypervisor.Hypervisor, context.Context, string, hypervisor.PersistFunc) error) (string, snapshot.Snapshot, error) {
	hyper, vm, err := FindVM(ctx, conf, vmRef)
	if err != nil {
		return "", nil, fmt.Errorf("find VM %s: %w", vmRef, err)
	}
	snapBackend, err := InitSnapshot(ctx, conf)
	if err != nil {
		return "", nil, err
	}
	// Fail on a taken name before the VM is even paused.
	if err = CheckSnapshotName(ctx, snapBackend, name); err != nil {
		return "", nil, err
	}

	log.WithFunc("core.captureVM").Infof(ctx, "%s VM %s ...", doing, vmRef)
	// persist runs inside the pause window; a hibernated VMM dies only after it succeeds.
	var snapID string
	if err = capture(hyper, ctx, vm.ID, func(cfg *types.SnapshotConfig, srcDir string) (pErr error) {
		snapID, pErr = persistSnapshotDir(ctx, snapBackend, cfg, srcDir, name, description)
		return pErr
	}); err != nil {
		return "", nil, err
	}
	return snapID, snapBackend, nil
}

// openSnapshotSource holds a fromSnapshot read lease until release, so delete/GC cannot reap the dir mid-copy.
func openSnapshotSource(ctx context.Context, conf *config.Config, fromSnapshot, fromDir string) (string, types.SnapshotConfig, func(), error) {
	if fromDir != "" {
		cfg, err := readVerifiedEnvelope(fromDir)
		if err != nil {
			return "", types.SnapshotConfig{}, nil, err
		}
		return fromDir, cfg, func() {}, nil
	}
	snapBackend, err := InitSnapshot(ctx, conf)
	if err != nil {
		return "", types.SnapshotConfig{}, nil, err
	}
	da, ok := snapBackend.(snapshot.Direct)
	if !ok {
		return "", types.SnapshotConfig{}, nil, fmt.Errorf("snapshot backend %s has no local data dir", snapBackend.Type())
	}
	dir, cfg, release, err := da.DataDir(ctx, fromSnapshot)
	if err != nil {
		return "", types.SnapshotConfig{}, nil, fmt.Errorf("open snapshot %s: %w", fromSnapshot, err)
	}
	return dir, cfg, release, nil
}

func cloudimgBasePath(ctx context.Context, conf *config.Config, blobIDs map[string]struct{}) (string, error) {
	_, cloudimgStore, err := InitImageBackendsForPull(ctx, conf)
	if err != nil {
		return "", err
	}
	for hex := range blobIDs {
		if cloudimgStore.OwnsBlob(hex) {
			return cloudimgStore.BlobPath(hex), nil
		}
	}
	return "", nil
}
