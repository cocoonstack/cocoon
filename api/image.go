package api

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"io"
	"strings"

	"github.com/google/go-containerregistry/pkg/name"
	"github.com/projecteru2/core/log"

	"github.com/cocoonstack/cocoon/config"
	imagebackend "github.com/cocoonstack/cocoon/images"
	"github.com/cocoonstack/cocoon/progress"
	"github.com/cocoonstack/cocoon/types"
	"github.com/cocoonstack/cocoon/utils"
)

func ListImages(ctx context.Context, conf *config.Config) ([]*types.Image, error) {
	backends, err := initImageBackends(ctx, conf)
	if err != nil {
		return nil, err
	}
	var all []*types.Image
	for _, b := range backends {
		imgs, err := b.List(ctx)
		if err != nil {
			return nil, fmt.Errorf("list %s: %w", b.Type(), err)
		}
		all = append(all, imgs...)
	}
	return all, nil
}

func InspectImage(ctx context.Context, conf *config.Config, ref string) (*types.Image, error) {
	backends, err := initImageBackends(ctx, conf)
	if err != nil {
		return nil, err
	}
	// Resolve owning backend first so cross-backend name collisions surface as ErrAmbiguous instead of iteration-order luck.
	_, img, err := resolveImageOwner(ctx, backends, ref)
	return img, err
}

// ImageByID returns the image whose full ID (sha256:<hex>) is id; a reference or an ID prefix names none.
func ImageByID(ctx context.Context, conf *config.Config, id string) (*types.Image, error) {
	backends, err := initImageBackends(ctx, conf)
	if err != nil {
		return nil, err
	}
	return imageByID(ctx, backends, id)
}

// DeleteImages deletes each ref from the one backend that holds it; next to an error it returns the refs deleted before it.
func DeleteImages(ctx context.Context, conf *config.Config, refs []string) ([]string, error) {
	backends, err := initImageBackends(ctx, conf)
	if err != nil {
		return nil, err
	}
	return deleteImages(ctx, backends, refs)
}

func PullImage(ctx context.Context, conf *config.Config, ref string, force bool, tracker progress.Tracker) (*types.Image, error) {
	ociStore, cloudimgStore, err := initImageBackendsForPull(ctx, conf)
	if err != nil {
		return nil, err
	}
	var store imagebackend.Images = ociStore
	if utils.IsURL(ref) {
		store = cloudimgStore
	}
	if err = store.Pull(ctx, ref, force, tracker); err != nil {
		return nil, fmt.Errorf("pull %s: %w", ref, err)
	}
	img, err := store.Inspect(ctx, ref)
	if err != nil {
		return nil, fmt.Errorf("inspect pulled image %s: %w", ref, err)
	}
	if img == nil {
		return nil, fmt.Errorf("pulled image %s is not in the %s store", ref, store.Type())
	}
	return img, nil
}

func ImportImageFiles(ctx context.Context, conf *config.Config, imageName, imageType string, tracker progress.Tracker, files ...string) error {
	ociStore, cloudimgStore, err := initImageBackendsForPull(ctx, conf)
	if err != nil {
		return err
	}
	var store imagebackend.Images = ociStore
	if imageType == types.ImageTypeCloudImg {
		store = cloudimgStore
	}
	if err = store.Import(ctx, imageName, tracker, files...); err != nil {
		return fmt.Errorf("import %s: %w", imageName, err)
	}
	return nil
}

func ImportImageStream(ctx context.Context, conf *config.Config, imageName, imageType string, tracker progress.Tracker, r io.Reader) error {
	ociStore, cloudimgStore, err := initImageBackendsForPull(ctx, conf)
	if err != nil {
		return err
	}
	if imageType == types.ImageTypeCloudImg {
		err = cloudimgStore.ImportFromReader(ctx, imageName, tracker, r)
	} else {
		err = ociStore.ImportFromReader(ctx, imageName, tracker, r)
	}
	if err != nil {
		return fmt.Errorf("import %s: %w", imageName, err)
	}
	return nil
}

func deleteImages(ctx context.Context, backends []imagebackend.Images, refs []string) ([]string, error) {
	// Resolve each ref to its owning backend so a name shared across OCI+cloudimg doesn't delete both.
	refsByBackend := map[imagebackend.Images][]string{}
	for _, ref := range refs {
		owner, _, err := resolveImageOwner(ctx, backends, ref)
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

func imageByID(ctx context.Context, backends []imagebackend.Images, id string) (*types.Image, error) {
	_, img, err := resolveImageOwner(ctx, backends, id)
	if err == nil && img.ID != id {
		return nil, imageNotFound(id)
	}
	return img, err
}

func resolveImageOwner(ctx context.Context, backends []imagebackend.Images, ref string) (imagebackend.Images, *types.Image, error) {
	var resolved *types.Image
	owner, err := resolveOwner(
		backends, ref, func(b imagebackend.Images) (bool, error) {
			img, err := b.Inspect(ctx, ref)
			if img != nil {
				resolved = img
			}
			return img != nil, err
		},
		imageNotFound(ref),
		fmt.Errorf("image %s: %w", ref, imagebackend.ErrAmbiguous),
	)
	return owner, resolved, err
}

func imageNotFound(ref string) error {
	return utils.WithKind(imagebackend.ErrNotFound, fmt.Errorf("image %q: not found in any backend", ref))
}

func resolveImage(ctx context.Context, backends []imagebackend.Images, vmCfg *types.VMConfig) (imagebackend.Images, []*types.StorageConfig, *types.BootConfig, error) {
	var owner imagebackend.Images
	var storageConfigs []*types.StorageConfig
	var bootCfg *types.BootConfig
	var backendErrs []string
	var failures []error
	for _, b := range backends {
		confs, boot, err := b.Config(ctx, vmCfg)
		if err != nil {
			backendErrs = append(backendErrs, fmt.Sprintf("%s: %v", b.Type(), err))
			if !errors.Is(err, imagebackend.ErrNotFound) {
				failures = append(failures, err)
			}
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
		kind := cmp.Or(errors.Join(failures...), imagebackend.ErrNotFound)
		return nil, nil, nil, utils.WithKind(kind, fmt.Errorf("image %q not resolved: %s", vmCfg.Image, strings.Join(backendErrs, "; ")))
	}
	return owner, storageConfigs, bootCfg, nil
}

// ensureImage pulls the digest-pinned base if it or its blobs are missing; only warns so VerifyBaseFiles surfaces the real error for imported images.
func ensureImage(ctx context.Context, backends []imagebackend.Images, vmCfg *types.VMConfig, haveBlobs bool) {
	logger := log.WithFunc("api.ensureImage")

	lookupRef := cmp.Or(vmCfg.ImageDigest, vmCfg.Image)

	for _, b := range backends {
		if b.Type() != vmCfg.ImageType {
			continue
		}
		img, inspectErr := b.Inspect(ctx, lookupRef)
		if inspectErr != nil {
			logger.Warnf(ctx, "inspect image %s: %v — will attempt pull", lookupRef, inspectErr)
		}
		if img != nil && haveBlobs {
			return
		}
		// Pull by digest when available — the tag may point at a different manifest than at snapshot time.
		pullRef := digestPullRef(vmCfg.Image, vmCfg.ImageDigest, vmCfg.ImageType)
		if shapeErr := validateRefShape(pullRef, vmCfg.ImageType); shapeErr != nil {
			logger.Warnf(ctx, "skipping auto-pull of %s: %v — pre-pull manually if missing", pullRef, shapeErr)
			return
		}
		logger.Infof(ctx, "base image or its blobs not found locally, pulling %s ...", pullRef)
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
