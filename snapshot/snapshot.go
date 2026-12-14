// Package snapshot defines the snapshot backend interfaces, export envelope, and cocoon.json sidecar.
package snapshot

import (
	"context"
	"errors"
	"io"

	"github.com/cocoonstack/cocoon/gc"
	"github.com/cocoonstack/cocoon/types"
)

var (
	// ErrNotFound is returned when a snapshot ref matches no record.
	ErrNotFound = errors.New("snapshot not found")
	ErrExists   = errors.New("snapshot already exists")
	ErrInUse    = errors.New("snapshot in use")
)

// Direct exposes the local data directory; the returned release ends the read lease that keeps delete/GC from reaping it and must be called exactly once.
type Direct interface {
	DataDir(ctx context.Context, ref string) (string, types.SnapshotConfig, func(), error)
}

// DirectCreator ingests a capture directory in place when srcDir shares a filesystem with the store; ok is false, srcDir intact, when it cannot.
type DirectCreator interface {
	CreateFromDir(ctx context.Context, cfg *types.SnapshotConfig, srcDir string) (id string, ok bool, err error)
}

// NameHolder reports a name held by a pending record Inspect does not resolve, so a save preflight rejects a taken name before the capture.
type NameHolder interface {
	NameOwner(ctx context.Context, name string) (id string, held bool, err error)
}

// CompressedExporter exports with compression (e.g. gzip).
type CompressedExporter interface {
	ExportCompressed(ctx context.Context, ref string) (io.ReadCloser, error)
}

// DirectoryExporter exports into a target dir with snapshot.json so rsync/NFS workflows skip the tar round-trip. Pairs with `vm clone --from-dir`.
type DirectoryExporter interface {
	ExportToDir(ctx context.Context, ref, dir string) error
}

// Snapshot manages snapshot lifecycle and storage.
type Snapshot interface {
	Type() string

	Create(ctx context.Context, cfg *types.SnapshotConfig, stream io.Reader) (string, error)
	List(ctx context.Context) ([]*types.Snapshot, error)
	Inspect(ctx context.Context, ref string) (*types.Snapshot, error)
	// Delete removes snapshots by ID or name and returns the IDs it deleted.
	Delete(ctx context.Context, refs []string) ([]string, error)
	Restore(ctx context.Context, ref string) (types.SnapshotConfig, io.ReadCloser, error)

	// Export streams the snapshot as a raw tar (snapshot.json entry first, then data files).
	Export(ctx context.Context, ref string) (io.ReadCloser, error)
	// Import reads a snapshot tar (gzip auto-detected); non-empty name/description override the envelope.
	Import(ctx context.Context, r io.Reader, name, description string) (string, error)

	RegisterGC(*gc.Orchestrator)
}
