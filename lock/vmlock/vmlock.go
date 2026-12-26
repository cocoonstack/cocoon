// Package vmlock resolves per-VM operation locks by vmID alone, so recordless consumers (orphan-netns GC, dead-source clone leases) derive the path without a record.
package vmlock

import (
	"context"
	"fmt"
	"path/filepath"

	"github.com/cocoonstack/cocoon/lock/flock"
	"github.com/cocoonstack/cocoon/utils"
)

const lockSuffix = ".lock"

func Path(rootDir, vmID string) string {
	return filepath.Join(lockDir(rootDir), vmID+lockSuffix)
}

// New returns vmID's operation lock, creating the lock directory on demand.
func New(rootDir, vmID string) (*flock.Lock, error) {
	p := Path(rootDir, vmID)
	if err := utils.EnsureDirs(filepath.Dir(p)); err != nil {
		return nil, err
	}
	return flock.NewTransient(p), nil
}

// NewSharedLease acquires vmID's shared operation lease, creating the lock directory on demand.
func NewSharedLease(ctx context.Context, rootDir, vmID string) (*flock.SharedLease, error) {
	p := Path(rootDir, vmID)
	if err := utils.EnsureDirs(filepath.Dir(p)); err != nil {
		return nil, fmt.Errorf("create VM lease directory: %w", err)
	}
	return flock.AcquireShared(ctx, p)
}

// NewExclusiveLease acquires vmID's operation lock on a file a child process can inherit, creating the lock directory on demand.
func NewExclusiveLease(ctx context.Context, rootDir, vmID string) (*flock.ExclusiveLease, error) {
	p := Path(rootDir, vmID)
	if err := utils.EnsureDirs(filepath.Dir(p)); err != nil {
		return nil, fmt.Errorf("create VM lease directory: %w", err)
	}
	return flock.AcquireExclusive(ctx, p)
}

// TryLock takes the VM ops lock without blocking; ok=false with a nil error means another operation owns it.
func TryLock(ctx context.Context, rootDir, vmID string) (unlock func(), ok bool, err error) {
	l, err := New(rootDir, vmID)
	if err != nil {
		return nil, false, err
	}
	locked, err := l.TryLock(ctx)
	if err != nil || !locked {
		return nil, false, err
	}
	return func() { _ = l.Unlock(ctx) }, true, nil
}

func lockDir(rootDir string) string {
	return filepath.Join(rootDir, "locks", "vm")
}
