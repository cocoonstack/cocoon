// Package oci implements the OCI image backend, which converts container layers to EROFS.
package oci

import (
	"context"
	"fmt"
	"io"
	"os"

	"github.com/projecteru2/core/log"

	"github.com/cocoonstack/cocoon/images"
	"github.com/cocoonstack/cocoon/meta"
	"github.com/cocoonstack/cocoon/progress"
	"github.com/cocoonstack/cocoon/types"
	"github.com/cocoonstack/cocoon/utils"
)

const (
	typ          = types.ImageTypeOCI
	serialPrefix = "cocoon-layer"
)

var _ images.Images = (*OCI)(nil)

// OCI converts OCI container layers to EROFS for Cloud Hypervisor.
type OCI struct {
	images.Ops[imageEntry]

	conf *Config
}

// New builds the OCI backend under rootDir; poolSize <= 0 means NumCPU.
func New(ctx context.Context, rootDir string, poolSize int, metaStore meta.Store) (*OCI, error) {
	logger := log.WithFunc("oci.New")

	cfg := NewConfig(rootDir, poolSize)
	if err := cfg.EnsureDirs(); err != nil {
		return nil, fmt.Errorf("ensure dirs: %w", err)
	}

	logger.Debugf(ctx, "OCI image backend initialized, pool size: %d", cfg.PoolSize)

	return &OCI{
		conf:          cfg,
		Store:         images.NewMetaStore[imageEntry](metaStore, NamespaceName),
		Typ:           typ,
		Base:          &cfg.BaseConfig,
		ExtraDisk:     func() ([]string, error) { return utils.ScanSubdirs(cfg.BootBaseDir()) },
		ExtraRemovers: []images.BlobRemover{func(hex string) error { return os.RemoveAll(cfg.BootDir(hex)) }},
	}, nil
}

func (o *OCI) Pull(ctx context.Context, image string, _ bool, tracker progress.Tracker) error {
	return pull(ctx, o.conf, o.Store, image, tracker)
}

func (o *OCI) Import(ctx context.Context, name string, tracker progress.Tracker, file ...string) error {
	return importTarLayers(ctx, o.conf, o.Store, name, tracker, file...)
}

func (o *OCI) ImportFromReader(ctx context.Context, name string, tracker progress.Tracker, r io.Reader) error {
	return importTarFromReader(ctx, o.conf, o.Store, name, tracker, r)
}

func (o *OCI) Config(ctx context.Context, vm *types.VMConfig) (configs []*types.StorageConfig, boot *types.BootConfig, err error) {
	err = o.Store.View(ctx, func(idx *imageIndex) error {
		_, entry, ok := images.LookupOne(idx.Images, vm.Image)
		if !ok {
			return utils.WithKind(images.ErrNotFound, fmt.Errorf("image %q not found for VM %s", vm.Image, vm.Name))
		}
		for j, layer := range entry.Layers {
			blobPath := o.conf.BlobPath(layer.Digest.Hex())
			if !utils.ValidFile(blobPath) {
				return fmt.Errorf("blob invalid for VM %s layer %d (%s)", vm.Name, j, layer.Digest)
			}
			configs = append(configs, &types.StorageConfig{
				Path:   blobPath,
				RO:     true,
				Serial: fmt.Sprintf("%s%d", serialPrefix, j),
				Role:   types.StorageRoleLayer,
			})
		}

		kernelPath := o.conf.KernelPath(entry.KernelLayer.Hex())
		initrdPath := o.conf.InitrdPath(entry.InitrdLayer.Hex())
		if !utils.ValidFile(kernelPath) {
			return fmt.Errorf("kernel invalid for VM %s (%s)", vm.Name, entry.KernelLayer)
		}
		if !utils.ValidFile(initrdPath) {
			return fmt.Errorf("initrd invalid for VM %s (%s)", vm.Name, entry.InitrdLayer)
		}
		// Stamped last: image resolution probes every backend, and a loser must not leave its identity on the VM.
		vm.ImageDigest = entry.EntryID()
		vm.ImageType = o.Type()
		boot = &types.BootConfig{
			KernelPath: kernelPath,
			InitrdPath: initrdPath,
		}
		return nil
	})
	return configs, boot, err
}
