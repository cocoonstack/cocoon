// Package cloudimg implements the cloud image backend for UEFI boot.
package cloudimg

import (
	"context"
	"fmt"
	"io"

	"github.com/projecteru2/core/log"

	"github.com/cocoonstack/cocoon/images"
	"github.com/cocoonstack/cocoon/meta"
	"github.com/cocoonstack/cocoon/progress"
	"github.com/cocoonstack/cocoon/types"
	"github.com/cocoonstack/cocoon/utils"
)

const typ = types.ImageTypeCloudImg

var _ images.Images = (*CloudImg)(nil)

// CloudImg stores cloud image blobs for UEFI boot under Cloud Hypervisor.
type CloudImg struct {
	images.Ops[imageEntry]

	conf *Config
}

// New builds the cloud image backend under rootDir; pullConns <= 0 defaults to 8 concurrent Range connections.
func New(ctx context.Context, rootDir string, pullConns int, metaStore meta.Store) (*CloudImg, error) {
	cfg := NewConfig(rootDir, pullConns)
	if err := cfg.EnsureDirs(); err != nil {
		return nil, fmt.Errorf("ensure dirs: %w", err)
	}

	log.WithFunc("cloudimg.New").Debugf(ctx, "cloud image backend initialized, pull conns: %d", cfg.PullConns)

	return &CloudImg{
		conf:  cfg,
		Store: images.NewMetaStore[imageEntry](metaStore, NamespaceName),
		Typ:   typ,
		Base:  &cfg.BaseConfig,
	}, nil
}

func (c *CloudImg) Pull(ctx context.Context, url string, force bool, tracker progress.Tracker) error {
	return pull(ctx, c.conf, c.Store, url, force, tracker)
}

func (c *CloudImg) Import(ctx context.Context, name string, tracker progress.Tracker, file ...string) error {
	if len(file) == 1 {
		return importQcow2File(ctx, c.conf, c.Store, name, tracker, file[0])
	}
	return importQcow2Concat(ctx, c.conf, c.Store, name, tracker, file...)
}

func (c *CloudImg) ImportFromReader(ctx context.Context, name string, tracker progress.Tracker, r io.Reader) error {
	return importQcow2Reader(ctx, c.conf, c.Store, name, tracker, r)
}

func (c *CloudImg) Config(ctx context.Context, vm *types.VMConfig) (configs []*types.StorageConfig, boot *types.BootConfig, err error) {
	err = c.Store.View(ctx, func(idx *imageIndex) error {
		_, entry, ok := images.LookupOne(idx.Images, vm.Image)
		if !ok {
			return utils.WithKind(images.ErrNotFound, fmt.Errorf("image %q not found for VM %s", vm.Image, vm.Name))
		}
		firmwarePath := images.FirmwarePath(c.conf.RootDir)
		if !utils.ValidFile(firmwarePath) {
			return fmt.Errorf("firmware not found: %s", firmwarePath)
		}
		blobPath := c.conf.BlobPath(entry.ContentSum.Hex())
		if !utils.ValidFile(blobPath) {
			return fmt.Errorf("blob invalid for VM %s (%s)", vm.Name, entry.ContentSum)
		}
		vm.ImageDigest = entry.EntryID()
		vm.ImageType = c.Type()

		configs = []*types.StorageConfig{{
			Path:   blobPath,
			RO:     true,
			Serial: "cocoon-base",
			Role:   types.StorageRoleLayer,
		}}
		boot = &types.BootConfig{FirmwarePath: firmwarePath}
		return nil
	})
	return configs, boot, err
}

func (c *CloudImg) BlobPath(hex string) string { return c.conf.BlobPath(hex) }
