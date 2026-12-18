package api

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"slices"

	"github.com/projecteru2/core/log"

	"github.com/cocoonstack/cocoon/config"
	"github.com/cocoonstack/cocoon/hypervisor"
	"github.com/cocoonstack/cocoon/meta"
	"github.com/cocoonstack/cocoon/snapshot"
	"github.com/cocoonstack/cocoon/types"
	"github.com/cocoonstack/cocoon/utils"
)

type captureFn func(hypervisor.Hypervisor, context.Context, string, hypervisor.PersistFunc) error

func SaveSnapshot(ctx context.Context, conf *config.Config, vmRef, name, description string) (string, error) {
	return captureVM(ctx, conf, vmRef, name, description, "snapshotting", hypervisor.Hypervisor.Snapshot)
}

func HibernateVM(ctx context.Context, conf *config.Config, vmRef, name, description string) (string, error) {
	return captureVM(ctx, conf, vmRef, name, description, "hibernating", hypervisor.Hypervisor.Hibernate)
}

// SavedSnapshot reads back a stored snapshot; a canceled ctx does not stop the read.
func SavedSnapshot(ctx context.Context, conf *config.Config, snapID string) (*types.Snapshot, error) {
	return inspectSnapshot(context.WithoutCancel(ctx), conf, snapID, "inspect saved snapshot "+snapID)
}

func InspectSnapshot(ctx context.Context, conf *config.Config, ref string) (*types.Snapshot, error) {
	return inspectSnapshot(ctx, conf, ref, "inspect")
}

// SnapshotByID returns the snapshot whose full ID is id; a name or an ID prefix names none.
func SnapshotByID(ctx context.Context, conf *config.Config, id string) (*types.Snapshot, error) {
	snap, err := inspectSnapshot(ctx, conf, id, "snapshot "+id)
	if errors.Is(err, meta.ErrAmbiguous) || err == nil && snap.ID != id {
		return nil, fmt.Errorf("snapshot %s: %w", id, snapshot.ErrNotFound)
	}
	return snap, err
}

// ListSnapshots lists the snapshots oldest first; a vmRef keeps only that VM's.
func ListSnapshots(ctx context.Context, conf *config.Config, vmRef string) ([]*types.Snapshot, error) {
	snapBackend, err := initSnapshot(ctx, conf)
	if err != nil {
		return nil, err
	}
	var filterIDs map[string]struct{}
	if vmRef != "" {
		_, vm, findErr := findVM(ctx, conf, vmRef)
		if findErr != nil {
			return nil, findErr
		}
		filterIDs = vm.SnapshotIDs
		if len(filterIDs) == 0 {
			return nil, nil
		}
	}
	snapshots, err := snapBackend.List(ctx)
	if err != nil {
		return nil, fmt.Errorf("list: %w", err)
	}
	if filterIDs != nil {
		snapshots = slices.DeleteFunc(snapshots, func(s *types.Snapshot) bool {
			_, ok := filterIDs[s.ID]
			return !ok
		})
	}
	slices.SortFunc(snapshots, func(a, b *types.Snapshot) int { return a.CreatedAt.Compare(b.CreatedAt) })
	return snapshots, nil
}

// CheckSnapshotName rejects an invalid or taken name; an empty name passes.
func CheckSnapshotName(ctx context.Context, conf *config.Config, snapName string) error {
	snapBackend, err := initSnapshot(ctx, conf)
	if err != nil {
		return err
	}
	return checkSnapshotName(ctx, snapBackend, snapName)
}

func ImportSnapshot(ctx context.Context, conf *config.Config, r io.Reader, name, description string) (string, error) {
	snapBackend, err := initSnapshot(ctx, conf)
	if err != nil {
		return "", err
	}
	snapID, err := snapBackend.Import(ctx, r, name, description)
	if err != nil {
		return "", fmt.Errorf("import: %w", err)
	}
	return snapID, nil
}

func ExportSnapshot(ctx context.Context, conf *config.Config, ref string, gzip bool) (io.ReadCloser, error) {
	snapBackend, err := initSnapshot(ctx, conf)
	if err != nil {
		return nil, err
	}
	var stream io.ReadCloser
	if gzip {
		compressor, ok := snapBackend.(snapshot.CompressedExporter)
		if !ok {
			return nil, fmt.Errorf("backend does not support compressed export")
		}
		stream, err = compressor.ExportCompressed(ctx, ref)
	} else {
		stream, err = snapBackend.Export(ctx, ref)
	}
	if err != nil {
		return nil, fmt.Errorf("export: %w", err)
	}
	return stream, nil
}

func ExportSnapshotToDir(ctx context.Context, conf *config.Config, ref, dir string) error {
	snapBackend, err := initSnapshot(ctx, conf)
	if err != nil {
		return err
	}
	exporter, ok := snapBackend.(snapshot.DirectoryExporter)
	if !ok {
		return fmt.Errorf("backend does not support directory export")
	}
	if err = exporter.ExportToDir(ctx, ref, dir); err != nil {
		return fmt.Errorf("export-to-dir: %w", err)
	}
	return nil
}

func DeleteSnapshots(ctx context.Context, conf *config.Config, refs []string) ([]string, error) {
	snapBackend, err := initSnapshot(ctx, conf)
	if err != nil {
		return nil, err
	}
	deleted, err := snapBackend.Delete(ctx, refs)
	if err != nil {
		return deleted, fmt.Errorf("rm: %w", err)
	}
	return deleted, nil
}

func captureVM(ctx context.Context, conf *config.Config, vmRef, name, description, doing string, capture captureFn) (string, error) {
	hyper, vm, err := findVM(ctx, conf, vmRef)
	if err != nil {
		return "", fmt.Errorf("find VM %s: %w", vmRef, err)
	}
	snapBackend, err := initSnapshot(ctx, conf)
	if err != nil {
		return "", err
	}
	// Fail on a taken name before the VM is even paused.
	if err = checkSnapshotName(ctx, snapBackend, name); err != nil {
		return "", err
	}

	log.WithFunc("api.captureVM").Infof(ctx, "%s VM %s ...", doing, vmRef)
	// persist runs inside the pause window; a hibernated VMM dies only after it succeeds.
	var snapID string
	if err = capture(hyper, ctx, vm.ID, func(cfg *types.SnapshotConfig, srcDir string) (pErr error) {
		snapID, pErr = persistSnapshotDir(ctx, snapBackend, cfg, srcDir, name, description)
		return pErr
	}); err != nil {
		return "", err
	}
	return snapID, nil
}

func inspectSnapshot(ctx context.Context, conf *config.Config, ref, op string) (*types.Snapshot, error) {
	snapBackend, err := initSnapshot(ctx, conf)
	if err != nil {
		return nil, err
	}
	snap, err := snapBackend.Inspect(ctx, ref)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", op, err)
	}
	return snap, nil
}

func checkSnapshotName(ctx context.Context, snapBackend snapshot.Snapshot, snapName string) error {
	if err := (&types.SnapshotConfig{Name: snapName}).Validate(); err != nil {
		return err
	}
	if snapName == "" {
		return nil
	}
	// Use the name index: Inspect misses a pending record from a killed save that still holds the name.
	nh, ok := snapBackend.(snapshot.NameHolder)
	if !ok {
		return fmt.Errorf("backend %s has no snapshot name index", snapBackend.Type())
	}
	id, held, err := nh.NameOwner(ctx, snapName)
	if err != nil {
		return fmt.Errorf("check snapshot name: %w", err)
	}
	if held {
		return utils.WithKind(snapshot.ErrExists, fmt.Errorf("snapshot name %q already exists (held by %s)", snapName, id))
	}
	return nil
}

// persistSnapshotDir stores a finalized capture dir; srcDir is consumed on every path.
func persistSnapshotDir(ctx context.Context, snapBackend snapshot.Snapshot, cfg *types.SnapshotConfig, srcDir, name, description string) (string, error) {
	logger := log.WithFunc("api.persistSnapshotDir")
	cfg.Name = name
	cfg.Description = description
	if dc, ok := snapBackend.(snapshot.DirectCreator); ok {
		id, done, err := dc.CreateFromDir(ctx, cfg, srcDir)
		if err != nil {
			os.RemoveAll(srcDir) //nolint:errcheck,gosec
			return "", fmt.Errorf("save snapshot: %w", err)
		}
		if done {
			logger.Info(ctx, "saved snapshot data (direct)")
			return id, nil
		}
	}
	stream := utils.TarDirStream(srcDir, func() {
		os.RemoveAll(srcDir) //nolint:errcheck,gosec
	})
	defer stream.Close() //nolint:errcheck
	defer utils.CloseOnCancel(ctx, stream)()
	logger.Info(ctx, "saving snapshot data ...")
	snapID, err := snapBackend.Create(ctx, cfg, stream)
	if err != nil {
		return "", fmt.Errorf("save snapshot: %w", err)
	}
	return snapID, nil
}
