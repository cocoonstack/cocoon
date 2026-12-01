package gc

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"
	"time"

	"github.com/projecteru2/core/log"
)

type runner struct {
	name    string
	recover func(ctx context.Context) []error
	read    func(ctx context.Context) (any, error)
	resolve func(ctx context.Context, snap any, others map[string]any) []string
	collect func(ctx context.Context, ids []string, snap any) error
}

// Orchestrator runs GC across all registered modules.
type Orchestrator struct {
	modules []runner
}

// New returns an Orchestrator with no registered modules.
func New() *Orchestrator { return &Orchestrator{} }

func (o *Orchestrator) Run(ctx context.Context) error {
	start := time.Now()
	logger := log.WithFunc("gc.Run")

	var errs []error
	for _, m := range o.modules {
		if m.recover == nil {
			continue
		}
		for _, err := range m.recover(ctx) {
			errs = append(errs, fmt.Errorf("gc recover %s: %w", m.name, err))
		}
	}

	snapshots := make(map[string]any, len(o.modules))
	for _, m := range o.modules {
		snap, err := m.read(ctx)
		if err != nil {
			return errors.Join(append(errs, fmt.Errorf("gc aborted: snapshot %s: %w", m.name, err))...)
		}
		snapshots[m.name] = snap
	}

	summary := make(map[string]int, len(o.modules))
	for _, m := range o.modules {
		snap := snapshots[m.name]
		ids := m.resolve(ctx, snap, snapshots)
		// Collect runs even with no ids: modules sweep stale temp/capture leftovers there.
		if err := m.collect(ctx, ids, snap); err != nil {
			errs = append(errs, fmt.Errorf("gc %s: %w", m.name, err))
		}
		if len(ids) > 0 {
			summary[m.name] = len(ids)
		}
	}
	logger.Infof(ctx, "completed: %s (failures: %d, duration: %s)",
		formatSummary(summary), len(errs), time.Since(start).Truncate(time.Millisecond))
	return errors.Join(errs...)
}

func (o *Orchestrator) Register[S any](m Module[S]) {
	o.modules = append(o.modules, runner{
		name:    m.Name,
		recover: m.Recover,
		read:    func(ctx context.Context) (any, error) { return m.ReadDB(ctx) },
		resolve: func(ctx context.Context, snap any, others map[string]any) []string {
			return m.Resolve(ctx, snap.(S), others)
		},
		collect: func(ctx context.Context, ids []string, snap any) error { return m.Collect(ctx, ids, snap.(S)) },
	})
}

func formatSummary(s map[string]int) string {
	if len(s) == 0 {
		return "nothing to collect"
	}
	parts := make([]string, 0, len(s))
	for _, k := range slices.Sorted(maps.Keys(s)) {
		parts = append(parts, fmt.Sprintf("%s=%d", k, s[k]))
	}
	return strings.Join(parts, " ")
}
