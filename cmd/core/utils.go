package core

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"strings"

	"github.com/google/go-containerregistry/pkg/name"
	"github.com/projecteru2/core/log"

	"github.com/cocoonstack/cocoon/config"
	"github.com/cocoonstack/cocoon/hypervisor"
	imagebackend "github.com/cocoonstack/cocoon/images"
	"github.com/cocoonstack/cocoon/progress"
	"github.com/cocoonstack/cocoon/snapshot"
	"github.com/cocoonstack/cocoon/types"
	"github.com/cocoonstack/cocoon/utils"
)

func FindVM(ctx context.Context, conf *config.Config, ref string) (hypervisor.Hypervisor, *types.VM, error) {
	hypers, err := InitAllHypervisors(ctx, conf)
	if err != nil {
		return nil, nil, err
	}
	return resolveVMOwner(ctx, hypers, ref)
}

// ResolveAttacher finds the VM and asserts that its backend can do op; errUnsupported names the refusal.
func ResolveAttacher[A any](ctx context.Context, conf *config.Config, ref, op string, errUnsupported error) (hypervisor.Hypervisor, A, error) {
	var zero A
	hyper, _, err := FindVM(ctx, conf, ref)
	if err != nil {
		return nil, zero, fmt.Errorf("%s: %w", op, err)
	}
	a, ok := hyper.(A)
	if !ok {
		return hyper, zero, fmt.Errorf("%s: backend %s: %w", op, hyper.Type(), errUnsupported)
	}
	return hyper, a, nil
}

func ListAllVMs(ctx context.Context, hypers []hypervisor.Hypervisor) ([]*types.VM, error) {
	var all []*types.VM
	for _, h := range hypers {
		vms, listErr := h.List(ctx)
		if listErr != nil {
			return nil, fmt.Errorf("list %s: %w", h.Type(), listErr)
		}
		all = append(all, vms...)
	}
	return all, nil
}

// RouteRefs resolves user refs to (hypervisor → full VM IDs).
func RouteRefs(ctx context.Context, hypers []hypervisor.Hypervisor, refs []string) (map[hypervisor.Hypervisor][]string, error) {
	result := map[hypervisor.Hypervisor][]string{}
	for _, ref := range refs {
		owner, vm, err := resolveVMOwner(ctx, hypers, ref)
		if err != nil {
			return nil, err
		}
		result[owner] = append(result[owner], vm.ID)
	}
	return result, nil
}

// ReconcileState reports vm's state and whether a Running record's VMM is gone; a stale record's runtime paths are cleared.
func ReconcileState(vm *types.VM) (types.VMState, bool) {
	if vm.State == types.VMStateRunning && !utils.IsProcessAlive(vm.PID) {
		vm.PID, vm.SocketPath, vm.VsockSocket, vm.ConsolePath = 0, "", "", ""
		return types.VMStateStopped, true
	}
	return vm.State, false
}

func ResolveImageOwner(ctx context.Context, backends []imagebackend.Images, ref string) (imagebackend.Images, *types.Image, error) {
	var resolved *types.Image
	owner, err := resolveOwner(
		backends, ref, func(b imagebackend.Images) (bool, error) {
			img, err := b.Inspect(ctx, ref)
			if img != nil {
				resolved = img
			}
			return img != nil, err
		},
		utils.WithKind(imagebackend.ErrNotFound, fmt.Errorf("image %q: not found in any backend", ref)),
		fmt.Errorf("image %s: %w", ref, imagebackend.ErrAmbiguous),
	)
	return owner, resolved, err
}

// DeleteImages deletes each ref from the one backend that holds it; next to an error it returns the refs deleted before it.
func DeleteImages(ctx context.Context, backends []imagebackend.Images, refs []string) ([]string, error) {
	// Resolve each ref to its owning backend so a name shared across OCI+cloudimg doesn't delete both.
	refsByBackend := map[imagebackend.Images][]string{}
	for _, ref := range refs {
		owner, _, err := ResolveImageOwner(ctx, backends, ref)
		if err != nil {
			return nil, err
		}
		refsByBackend[owner] = append(refsByBackend[owner], ref)
	}

	var deleted []string
	for _, backend := range backends {
		owned := refsByBackend[backend]
		if len(owned) == 0 {
			continue
		}
		done, err := backend.Delete(ctx, owned)
		if err != nil {
			return deleted, fmt.Errorf("delete %s: %w", backend.Type(), err)
		}
		deleted = append(deleted, done...)
	}
	return deleted, nil
}

// CloseOnCancel closes c when ctx is canceled; callers `defer CloseOnCancel(ctx, c)()` to stop the watcher on return.
func CloseOnCancel(ctx context.Context, c io.Closer) func() bool {
	return context.AfterFunc(ctx, func() {
		c.Close() //nolint:errcheck,gosec
	})
}

// CheckSnapshotName rejects an invalid or taken name; an empty name passes.
func CheckSnapshotName(ctx context.Context, snapBackend snapshot.Snapshot, snapName string) error {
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

func resolveImage(ctx context.Context, backends []imagebackend.Images, vmCfg *types.VMConfig) (imagebackend.Images, []*types.StorageConfig, *types.BootConfig, error) {
	var owner imagebackend.Images
	var storageConfigs []*types.StorageConfig
	var bootCfg *types.BootConfig
	var backendErrs []string
	for _, b := range backends {
		confs, boot, err := b.Config(ctx, vmCfg)
		if err != nil {
			backendErrs = append(backendErrs, fmt.Sprintf("%s: %v", b.Type(), err))
			continue
		}
		if owner != nil {
			return nil, nil, nil, fmt.Errorf("image %s: %w (matched both %s and %s)",
				vmCfg.Image, imagebackend.ErrAmbiguous, owner.Type(), b.Type())
		}
		owner = b
		storageConfigs = confs
		bootCfg = boot
	}
	if owner == nil {
		return nil, nil, nil, fmt.Errorf("image %q not resolved: %s", vmCfg.Image, strings.Join(backendErrs, "; "))
	}
	return owner, storageConfigs, bootCfg, nil
}

// ensureImage pulls the digest-pinned base if missing; only warns so VerifyBaseFiles surfaces the real error for imported images.
func ensureImage(ctx context.Context, backends []imagebackend.Images, vmCfg *types.VMConfig) {
	logger := log.WithFunc("core.ensureImage")

	lookupRef := cmp.Or(vmCfg.ImageDigest, vmCfg.Image)

	for _, b := range backends {
		if b.Type() != vmCfg.ImageType {
			continue
		}
		img, inspectErr := b.Inspect(ctx, lookupRef)
		if inspectErr != nil {
			logger.Warnf(ctx, "inspect image %s: %v — will attempt pull", lookupRef, inspectErr)
		}
		if img != nil {
			return
		}
		// Pull by digest when available — the tag may point at a different manifest than at snapshot time.
		pullRef := digestPullRef(vmCfg.Image, vmCfg.ImageDigest, vmCfg.ImageType)
		if shapeErr := validateRefShape(pullRef, vmCfg.ImageType); shapeErr != nil {
			logger.Warnf(ctx, "skipping auto-pull of %s: %v — pre-pull manually if missing", pullRef, shapeErr)
			return
		}
		logger.Infof(ctx, "base image not found locally, pulling %s ...", pullRef)
		// Pinned digest with no local hit: force past cloudimg's URL-keyed cache.
		needForce := vmCfg.ImageDigest != ""
		if pullErr := b.Pull(ctx, pullRef, needForce, progress.Nop); pullErr != nil {
			logger.Warnf(ctx, "auto-pull %s failed (imported image?): %v — clone may fail if base layers are missing", pullRef, pullErr)
			return
		}
		// cloudimg has no digest pinning, so a pull may drift; verify the digest after.
		if vmCfg.ImageDigest != "" && pullRef == vmCfg.Image {
			img, err := b.Inspect(ctx, vmCfg.ImageDigest)
			if err != nil || img == nil {
				logger.Warnf(ctx, "pulled %s but expected digest %s not found locally — clone may fail in VerifyBaseFiles", pullRef, vmCfg.ImageDigest)
				return
			}
		}
		logger.Infof(ctx, "base image %s pulled successfully", pullRef)
		return
	}
}

// persistSnapshotDir stores a finalized capture dir; srcDir is consumed on every path.
func persistSnapshotDir(ctx context.Context, snapBackend snapshot.Snapshot, cfg *types.SnapshotConfig, srcDir, name, description string) (string, error) {
	logger := log.WithFunc("core.persistSnapshotDir")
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
	defer CloseOnCancel(ctx, stream)()
	logger.Info(ctx, "saving snapshot data ...")
	snapID, err := snapBackend.Create(ctx, cfg, stream)
	if err != nil {
		return "", fmt.Errorf("save snapshot: %w", err)
	}
	return snapID, nil
}

type typed interface{ Type() string }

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

// validateRefShape rejects URL/OCI ref mismatches before any backend runs.
func validateRefShape(ref, imageType string) error {
	switch imageType {
	case types.ImageTypeCloudImg:
		if !utils.IsURL(ref) {
			return fmt.Errorf("cloudimg ref %q is not an http(s) URL (imported or bare OCI ref?)", ref)
		}
	case types.ImageTypeOCI:
		if _, err := name.ParseReference(ref); err != nil {
			return fmt.Errorf("oci ref %q is not a valid OCI reference: %w", ref, err)
		}
	}
	return nil
}

func digestPullRef(image, digest, imageType string) string {
	if digest == "" || imageType != types.ImageTypeOCI {
		return image
	}
	ref, err := name.ParseReference(image)
	if err != nil {
		return image
	}
	return ref.Context().String() + "@" + digest
}
