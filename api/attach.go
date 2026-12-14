package api

import (
	"context"
	"fmt"

	"github.com/cocoonstack/cocoon/config"
	"github.com/cocoonstack/cocoon/extend/balloon"
	"github.com/cocoonstack/cocoon/extend/disk"
	"github.com/cocoonstack/cocoon/extend/fs"
	"github.com/cocoonstack/cocoon/extend/vfio"
	"github.com/cocoonstack/cocoon/snapshot"
	"github.com/cocoonstack/cocoon/types"
)

func AttachFS(ctx context.Context, conf *config.Config, ref string, spec fs.Spec) (string, error) {
	_, a, err := resolveAttacher[fs.Attacher](ctx, conf, ref, "fs attach", fs.ErrUnsupportedBackend)
	if err != nil {
		return "", err
	}
	return a.FsAttach(ctx, ref, spec)
}

func DetachFS(ctx context.Context, conf *config.Config, ref, tag string) error {
	_, a, err := resolveAttacher[fs.Attacher](ctx, conf, ref, "fs detach", fs.ErrUnsupportedBackend)
	if err != nil {
		return err
	}
	return a.FsDetach(ctx, ref, tag)
}

func AttachDevice(ctx context.Context, conf *config.Config, ref string, spec vfio.Spec) (string, error) {
	_, a, err := resolveAttacher[vfio.Attacher](ctx, conf, ref, "device attach", vfio.ErrUnsupportedBackend)
	if err != nil {
		return "", err
	}
	return a.DeviceAttach(ctx, ref, spec)
}

func DetachDevice(ctx context.Context, conf *config.Config, ref, id string) error {
	_, a, err := resolveAttacher[vfio.Attacher](ctx, conf, ref, "device detach", vfio.ErrUnsupportedBackend)
	if err != nil {
		return err
	}
	return a.DeviceDetach(ctx, ref, id)
}

func AttachDisk(ctx context.Context, conf *config.Config, ref string, spec disk.Spec) (string, []string, error) {
	hyper, a, err := resolveAttacher[disk.Attacher](ctx, conf, ref, "disk attach", disk.ErrUnsupportedBackend)
	if err != nil {
		return "", nil, err
	}
	id, err := a.DiskAttach(ctx, ref, spec)
	if err != nil || !IsFirecracker(hyper.Type()) {
		return id, nil, err
	}
	return id, []string{pciRescanHint}, nil
}

func DetachDisk(ctx context.Context, conf *config.Config, ref, name string) ([]string, error) {
	hyper, a, err := resolveAttacher[disk.Attacher](ctx, conf, ref, "disk detach", disk.ErrUnsupportedBackend)
	if err != nil {
		return nil, err
	}
	if err = a.DiskDetach(ctx, ref, name); err != nil || !IsFirecracker(hyper.Type()) {
		return nil, err
	}
	return []string{pciDiskRemoveHint}, nil
}

func BalloonVM(ctx context.Context, conf *config.Config, ref string, spec balloon.Spec) (balloon.Status, error) {
	_, r, err := resolveAttacher[balloon.Resizer](ctx, conf, ref, "vm balloon", balloon.ErrUnsupported)
	if err != nil {
		return balloon.Status{}, err
	}
	return r.BalloonResize(ctx, ref, spec)
}

// AttachSnapshotDisk attaches a private copy of the COW disk of a local snapshot, or of an exported directory when fromDir is set, to a running VM.
func AttachSnapshotDisk(ctx context.Context, conf *config.Config, vmRef, fromSnapshot, fromDir string) (name, id, format string, err error) {
	_, a, err := resolveAttacher[disk.SnapshotAttacher](ctx, conf, vmRef, "snapshot disk attach", disk.ErrUnsupportedBackend)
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

// openSnapshotSource holds a fromSnapshot read lease until release, so delete/GC cannot reap the dir mid-copy.
func openSnapshotSource(ctx context.Context, conf *config.Config, fromSnapshot, fromDir string) (string, types.SnapshotConfig, func(), error) {
	if fromDir != "" {
		cfg, err := readVerifiedEnvelope(fromDir)
		if err != nil {
			return "", types.SnapshotConfig{}, nil, err
		}
		return fromDir, cfg, func() {}, nil
	}
	snapBackend, err := initSnapshot(ctx, conf)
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
	_, cloudimgStore, err := initImageBackendsForPull(ctx, conf)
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
