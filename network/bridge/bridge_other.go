//go:build !linux

package bridge

import (
	"context"
	"fmt"
	"runtime"

	"github.com/cocoonstack/cocoon/config"
	"github.com/cocoonstack/cocoon/gc"
	"github.com/cocoonstack/cocoon/network"
)

var errUnsupported = fmt.Errorf("bridge TAP networking requires Linux (running on %s)", runtime.GOOS)

// Bridge has no instance off Linux: New always fails.
type Bridge struct{ network.Network }

func New(_ *config.Config, _ string) (*Bridge, error) {
	return nil, errUnsupported
}

// GCModule returns a no-op GC module on non-Linux — bridge TAPs don't exist.
func GCModule(_ string, _ network.VMInUse) gc.Module[struct{}] {
	return gc.Module[struct{}]{
		Name:    typ,
		ReadDB:  func(context.Context) (struct{}, error) { return struct{}{}, nil },
		Resolve: func(context.Context, struct{}, map[string]any) []string { return nil },
		Collect: func(context.Context, []string, struct{}) error { return nil },
	}
}

func CleanupTAPs(_ string, _ []string) {}
