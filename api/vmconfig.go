package api

import (
	"cmp"
	"fmt"
	"path/filepath"
	"runtime"
	"strings"

	"github.com/google/go-containerregistry/pkg/name"

	"github.com/cocoonstack/cocoon/cgroup"
	"github.com/cocoonstack/cocoon/config"
	"github.com/cocoonstack/cocoon/images"
	"github.com/cocoonstack/cocoon/types"
	"github.com/cocoonstack/cocoon/utils"
)

// Only a firmware boot gives an arm64 guest ACPI.
var kernelViaFirmware = runtime.GOARCH == "arm64"

func completeCreateConfig(cfg *types.VMConfig) error {
	cfg.Name = cmp.Or(cfg.Name, sanitizeVMName(cfg.Image))
	if err := normalizeDataDiskSpecs(cfg.DataDisks); err != nil {
		return err
	}
	if err := cfg.Validate(); err != nil {
		return err
	}
	return cgroup.ResolveKnobs(&cfg.Config).Validate()
}

// cloneVMConfig builds a clone's VMConfig; cgroup knobs come from req alone, never the snapshot.
func cloneVMConfig(snapCfg types.SnapshotConfig, req CloneRequest) (*types.VMConfig, error) {
	if err := validateRestoreMode(req.RestoreMode); err != nil {
		return nil, err
	}
	if err := validateNetworkChoice(req.Network, req.Bridge); err != nil {
		return nil, err
	}
	if err := normalizeDataDiskSpecs(req.DataDisks); err != nil {
		return nil, err
	}
	cfg := &types.VMConfig{
		Config:      snapCfg.Config,
		Name:        req.Name,
		DataDisks:   req.DataDisks,
		RestoreMode: req.RestoreMode,
	}
	cfg.QueueSize = cmp.Or(req.QueueSize, cfg.QueueSize)
	cfg.DiskQueueSize = cmp.Or(req.DiskQueueSize, cfg.DiskQueueSize)
	cfg.Network = cmp.Or(req.Network, cfg.Network)
	if req.NoDirectIO != nil {
		cfg.NoDirectIO = *req.NoDirectIO
	}
	cfg.CgroupKnobs = req.CgroupKnobs
	if err := cgroup.ResolveKnobs(&cfg.Config).Validate(); err != nil {
		return nil, err
	}
	return cfg, nil
}

// restoreVMConfig builds VMConfig for restore: guest resources from the snapshot; Name, Network, and cgroup knobs from the VM (host-side state survives restore).
func restoreVMConfig(vm *types.VM, snapCfg types.SnapshotConfig, restoreMode string) (*types.VMConfig, error) {
	if snapCfg.NICs != len(vm.NetworkConfigs) {
		return nil, utils.Invalidf("nic count mismatch: vm has %d, snapshot has %d",
			len(vm.NetworkConfigs), snapCfg.NICs)
	}
	cfg := snapCfg.Config
	cfg.Network = vm.Config.Network
	cfg.CgroupKnobs = vm.Config.CgroupKnobs
	if err := validateRestoreMode(restoreMode); err != nil {
		return nil, err
	}
	result := &types.VMConfig{
		Config:      cfg,
		Name:        vm.Config.Name,
		RestoreMode: restoreMode,
	}
	if err := result.Validate(); err != nil {
		return nil, fmt.Errorf("snapshot config: %w", err)
	}
	// The kept knobs must fit the snapshot's vCPU count before the destructive phase — a bad combination retries into the same failure.
	if err := cgroup.ResolveKnobs(&result.Config).Validate(); err != nil {
		return nil, err
	}
	return result, nil
}

func validateRestoreMode(mode string) error {
	switch mode {
	case "", "copy", "ondemand", "mmap":
		return nil
	default:
		return utils.Invalidf("--restore-mode must be copy, ondemand or mmap, got %q", mode)
	}
}

func ensureFirmwarePath(conf *config.Config, bootCfg *types.BootConfig, typ config.HypervisorType) error {
	if bootCfg == nil || bootCfg.FirmwarePath != "" {
		return nil
	}
	firmwarePath := images.FirmwarePath(conf.RootDir)
	switch {
	case bootCfg.KernelPath == "":
		bootCfg.FirmwarePath = firmwarePath
	case kernelViaFirmware && typ != config.HypervisorFirecracker:
		if !utils.ValidFile(firmwarePath) {
			return fmt.Errorf("firmware not found: %s", firmwarePath)
		}
		bootCfg.FirmwarePath = firmwarePath
	}
	return nil
}

func sanitizeVMName(image string) string {
	ref, err := name.ParseReference(image)
	if err != nil {
		n := strings.ReplaceAll(image, "/", "-")
		n = strings.ReplaceAll(n, ":", "-")
		n = "cocoon-" + n
		return n[:min(len(n), 63)]
	}

	repo := strings.TrimPrefix(ref.Context().RepositoryStr(), "library/")
	n := "cocoon-" + strings.ReplaceAll(repo, "/", "-")

	// Skip digest — too long for a VM name.
	if tag, ok := ref.(name.Tag); ok && tag.TagStr() != "latest" {
		n += "-" + tag.TagStr()
	}

	return n[:min(len(n), 63)]
}

func normalizeDataDiskSpecs(specs []types.DataDiskSpec) error {
	used := make(map[string]bool)
	for _, s := range specs {
		if s.Size < types.MinDataDiskSize {
			return utils.Invalidf("--data-disk: size %d below the %d-byte minimum", s.Size, types.MinDataDiskSize)
		}
		if s.Name == "" {
			continue
		}
		if !types.ValidDataDiskName(s.Name) {
			return utils.Invalidf("--data-disk: invalid name %q", s.Name)
		}
		if used[s.Name] {
			return utils.Invalidf("--data-disk: name %q duplicated", s.Name)
		}
		used[s.Name] = true
	}
	autoIdx := 1
	for i := range specs {
		specs[i].FSType = cmp.Or(specs[i].FSType, types.FSTypeExt4)
		if specs[i].FSType != types.FSTypeExt4 && specs[i].FSType != types.FSTypeNone {
			return utils.Invalidf("--data-disk: unsupported fstype %q", specs[i].FSType)
		}
		if specs[i].Name == "" {
			for {
				candidate := fmt.Sprintf("data%d", autoIdx)
				autoIdx++
				if !used[candidate] {
					specs[i].Name = candidate
					used[candidate] = true
					break
				}
			}
		}
		if specs[i].MountPoint == nil && specs[i].FSType != types.FSTypeNone {
			specs[i].MountPoint = new("/mnt/" + specs[i].Name)
		}
		switch mp := specs[i].ResolvedMountPoint(); {
		case mp == "":
		case specs[i].FSType == types.FSTypeNone:
			return utils.Invalidf("--data-disk %s: fstype=none requires empty mount", specs[i].Name)
		case !filepath.IsAbs(mp) || strings.ContainsAny(mp, "\x00\n"):
			return utils.Invalidf("--data-disk %s: invalid mount %q", specs[i].Name, mp)
		}
	}
	return nil
}
