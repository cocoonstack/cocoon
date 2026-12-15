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

type FSResult struct {
	ID  string `json:"id,omitempty"`
	Tag string `json:"tag"`
	VM  string `json:"vm"`
}

type DeviceResult struct {
	ID  string `json:"id"`
	PCI string `json:"pci,omitempty"`
	VM  string `json:"vm"`
}

type DiskResult struct {
	VM     string   `json:"vm"`
	Name   string   `json:"name"`
	ID     string   `json:"id,omitempty"`
	Format string   `json:"format,omitempty"`
	Hints  []string `json:"hints,omitempty"`
}

type BalloonResult struct {
	VM string `json:"vm"`
	balloon.Status
}

func AttachFS(ctx context.Context, conf *config.Config, ref string, spec fs.Spec) (FSResult, error) {
	_, a, err := resolveAttacher[fs.Attacher](ctx, conf, ref, "fs attach", fs.ErrUnsupportedBackend)
	if err != nil {
		return FSResult{}, err
	}
	id, err := a.FsAttach(ctx, ref, spec)
	return FSResult{ID: id, Tag: spec.Tag, VM: ref}, err
}

func DetachFS(ctx context.Context, conf *config.Config, ref, tag string) (FSResult, error) {
	_, a, err := resolveAttacher[fs.Attacher](ctx, conf, ref, "fs detach", fs.ErrUnsupportedBackend)
	if err != nil {
		return FSResult{}, err
	}
	return FSResult{Tag: tag, VM: ref}, a.FsDetach(ctx, ref, tag)
}

func AttachDevice(ctx context.Context, conf *config.Config, ref string, spec vfio.Spec) (DeviceResult, error) {
	_, a, err := resolveAttacher[vfio.Attacher](ctx, conf, ref, "device attach", vfio.ErrUnsupportedBackend)
	if err != nil {
		return DeviceResult{}, err
	}
	id, err := a.DeviceAttach(ctx, ref, spec)
	return DeviceResult{ID: id, PCI: spec.PCI, VM: ref}, err
}

func DetachDevice(ctx context.Context, conf *config.Config, ref, id string) (DeviceResult, error) {
	_, a, err := resolveAttacher[vfio.Attacher](ctx, conf, ref, "device detach", vfio.ErrUnsupportedBackend)
	if err != nil {
		return DeviceResult{}, err
	}
	return DeviceResult{ID: id, VM: ref}, a.DeviceDetach(ctx, ref, id)
}

func AttachDisk(ctx context.Context, conf *config.Config, ref string, spec disk.Spec) (DiskResult, error) {
	hyper, a, err := resolveAttacher[disk.Attacher](ctx, conf, ref, "disk attach", disk.ErrUnsupportedBackend)
	if err != nil {
		return DiskResult{}, err
	}
	res := DiskResult{VM: ref, Name: spec.Name}
	if res.ID, err = a.DiskAttach(ctx, ref, spec); err == nil && IsFirecracker(hyper.Type()) {
		res.Hints = []string{pciRescanHint}
	}
	return res, err
}

func DetachDisk(ctx context.Context, conf *config.Config, ref, name string) (DiskResult, error) {
	hyper, a, err := resolveAttacher[disk.Attacher](ctx, conf, ref, "disk detach", disk.ErrUnsupportedBackend)
	if err != nil {
		return DiskResult{}, err
	}
	res := DiskResult{VM: ref, Name: name}
	if err = a.DiskDetach(ctx, ref, name); err == nil && IsFirecracker(hyper.Type()) {
		res.Hints = []string{pciDiskRemoveHint}
	}
	return res, err
}

func BalloonVM(ctx context.Context, conf *config.Config, ref string, spec balloon.Spec) (BalloonResult, error) {
	_, r, err := resolveAttacher[balloon.Resizer](ctx, conf, ref, "vm balloon", balloon.ErrUnsupported)
	if err != nil {
		return BalloonResult{}, err
	}
	st, err := r.BalloonResize(ctx, ref, spec)
	return BalloonResult{VM: ref, Status: st}, err
}

// AttachSnapshotDisk attaches a private copy of the COW disk of a local snapshot, or of an exported directory when fromDir is set, to a running VM.
func AttachSnapshotDisk(ctx context.Context, conf *config.Config, vmRef, fromSnapshot, fromDir string) (DiskResult, error) {
	_, a, err := resolveAttacher[disk.SnapshotAttacher](ctx, conf, vmRef, "snapshot disk attach", disk.ErrUnsupportedBackend)
	if err != nil {
		return DiskResult{}, err
	}
	dir, cfg, release, err := openSnapshotSource(ctx, conf, fromSnapshot, fromDir)
	if err != nil {
		return DiskResult{}, err
	}
	defer release()
	_, cloudimgStore, err := initImageBackendsForPull(ctx, conf)
	if err != nil {
		return DiskResult{}, err
	}
	var basePath string
	for hex := range cfg.ImageBlobIDs {
		if cloudimgStore.OwnsBlob(hex) {
			basePath = cloudimgStore.BlobPath(hex)
			break
		}
	}
	res := DiskResult{VM: vmRef, Name: disk.SnapshotName(cfg.ID)}
	res.ID, res.Format, err = a.DiskAttachSnapshot(ctx, vmRef, disk.SnapshotSource{Dir: dir, Name: res.Name, BlobIDs: cfg.ImageBlobIDs, BasePath: basePath})
	return res, err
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
