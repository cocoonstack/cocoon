package api

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"github.com/projecteru2/core/log"

	"github.com/cocoonstack/cocoon/config"
	"github.com/cocoonstack/cocoon/hypervisor"
	"github.com/cocoonstack/cocoon/types"
)

type typed interface{ Type() string }

func findVM(ctx context.Context, conf *config.Config, ref string) (hypervisor.Hypervisor, *types.VM, error) {
	hypers, err := InitAllHypervisors(ctx, conf)
	if err != nil {
		return nil, nil, err
	}
	return resolveVMOwner(ctx, hypers, ref)
}

func resolveAttacher[A any](ctx context.Context, conf *config.Config, ref, op string, errUnsupported error) (hypervisor.Hypervisor, A, error) {
	var zero A
	hyper, _, err := findVM(ctx, conf, ref)
	if err != nil {
		return nil, zero, fmt.Errorf("%s: %w", op, err)
	}
	a, ok := hyper.(A)
	if !ok {
		return hyper, zero, fmt.Errorf("%s: backend %s: %w", op, hyper.Type(), errUnsupported)
	}
	return hyper, a, nil
}

func refreshVM(ctx context.Context, hyper hypervisor.Hypervisor, vm *types.VM) *types.VM {
	info, err := hyper.Inspect(ctx, vm.ID)
	if err != nil {
		log.WithFunc("api.refreshVM").Warnf(ctx, "refresh VM %s: %v (output may be stale)", vm.ID, err)
		return vm
	}
	return info
}

func resolveVMOwner(ctx context.Context, hypers []hypervisor.Hypervisor, ref string) (hypervisor.Hypervisor, *types.VM, error) {
	var resolved *types.VM
	owner, err := resolveOwner(
		hypers, ref, func(h hypervisor.Hypervisor) (bool, error) {
			vm, err := h.Inspect(ctx, ref)
			if err == nil && vm != nil {
				resolved = vm
				return true, nil
			}
			if err != nil && !errors.Is(err, hypervisor.ErrNotFound) {
				return false, err
			}
			return false, nil
		},
		fmt.Errorf("vm %s: %w", ref, hypervisor.ErrNotFound),
		fmt.Errorf("vm %s: %w", ref, hypervisor.ErrAmbiguous),
	)
	return owner, resolved, err
}

func resolveOwner[T typed](backends []T, ref string, found func(T) (bool, error), notFound, ambiguous error) (T, error) {
	var matches []T
	var zero T
	for _, b := range backends {
		ok, err := found(b)
		if err != nil {
			return zero, fmt.Errorf("inspect %s in %s: %w", ref, b.Type(), err)
		}
		if ok {
			matches = append(matches, b)
		}
	}
	switch len(matches) {
	case 0:
		return zero, notFound
	case 1:
		return matches[0], nil
	default:
		names := make([]string, len(matches))
		for i, b := range matches {
			names[i] = b.Type()
		}
		return zero, fmt.Errorf("%w (backends: %s)", ambiguous, strings.Join(names, ", "))
	}
}
