// Package gc runs modular garbage collection: recovery precedes discovery, snapshots are loose, and every destructive decision is revalidated by the module under its own entity locks and tombstone leases.
package gc

import "context"

// Module[S] is a typed GC participant; S is the snapshot type ReadDB returns and Resolve consumes.
type Module[S any] struct {
	Name string

	// Recover optionally resumes tombstones by phase, so a deleting entry whose data is gone never reappears as a candidate.
	Recover func(ctx context.Context) []error

	// ReadDB reads the module's current state (self-locking snapshot).
	ReadDB func(ctx context.Context) (S, error)

	// Resolve returns IDs to delete; others holds snapshots from peer modules.
	Resolve func(ctx context.Context, snap S, others map[string]any) []string

	Collect func(ctx context.Context, ids []string, snap S) error
}
