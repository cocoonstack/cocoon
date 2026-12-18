// Package meta is the unified metadata layer: record-granularity transactions over per-deployment engines (sqlite default, json legacy).
package meta

import (
	"context"
	"encoding/json/jsontext"
	"errors"
	"fmt"
	"slices"
)

const (
	// CommitDurable fsyncs on commit; the default durability class.
	CommitDurable CommitMode = iota
	// CommitRelaxed may lose the un-checkpointed tail on power loss; the store stays consistent.
	CommitRelaxed

	// RelaxedOK marks one write as acceptable to lose, permitting it inside a CommitRelaxed transaction.
	RelaxedOK WriteOpt = 1
)

var (
	ErrNotFound  = errors.New("record not found")
	ErrConflict  = errors.New("record conflict")
	ErrAmbiguous = errors.New("ambiguous ref")
	ErrBusy      = errors.New("store busy")
	ErrCorrupt   = errors.New("store corrupt")
	ErrNoSpace   = errors.New("no space left on store")
	ErrIO        = errors.New("store io error")
	// ErrDurabilityContract reports a durable-default write inside a CommitRelaxed transaction.
	ErrDurabilityContract = errors.New("durable-default write in relaxed transaction")
	// ErrScope reports access to a namespace the transaction did not declare.
	ErrScope = errors.New("namespace not in transaction scope")
)

// CommitMode selects a transaction's durability class.
type CommitMode uint8

// WriteOpt modifies a single write; see RelaxedOK.
type WriteOpt uint8

// Scope declares, before the closure runs, every namespace a transaction touches.
type Scope struct {
	Write string
	Read  []string
}

// Store is the engine-neutral transaction boundary. Closures must be pure and retryable.
type Store interface {
	// View runs fn over a consistent snapshot of the given namespaces.
	View(ctx context.Context, nss []string, fn ViewFunc) error
	// Update runs fn in a serializable transaction writing sc.Write; commit follows mode.
	Update(ctx context.Context, sc Scope, mode CommitMode, fn UpdateFunc) error
	// Events returns a coalesced change signal; release unsubscribes.
	Events(ctx context.Context) (<-chan struct{}, func(), error)
	Close() error
}

// Reader is the raw read SPI transactions hand to Collection; values returned are detached from engine state.
type Reader interface {
	GetRaw(ctx context.Context, ns, table, id string) (jsontext.Value, bool, error)
	// ScanRaw yields records in an engine-defined order; callers that need an order sort.
	ScanRaw(ctx context.Context, ns, table string, fn RawScanFunc) error
}

// RawScanFunc receives one raw record per ScanRaw visit.
type RawScanFunc func(id string, raw jsontext.Value) error

type ViewFunc func(Reader) error

type UpdateFunc func(Writer) error

// Writer is the raw write SPI; relaxedOK mirrors the per-op RelaxedOK opt-in.
type Writer interface {
	Reader
	PutRaw(ctx context.Context, ns, table, id string, raw jsontext.Value, relaxedOK bool) error
	DeleteRaw(ctx context.Context, ns, table, id string, relaxedOK bool) error
}

// CheckWriteScope enforces write scope and durability for one write.
func CheckWriteScope(ns, write string, mode CommitMode, relaxedOK bool) error {
	if ns != write {
		return fmt.Errorf("write %s: %w", ns, ErrScope)
	}
	if mode == CommitRelaxed && !relaxedOK {
		return fmt.Errorf("write %s: %w", ns, ErrDurabilityContract)
	}
	return nil
}

func relaxedOK(opts []WriteOpt) bool {
	return slices.Contains(opts, RelaxedOK)
}
