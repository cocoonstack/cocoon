package api

import (
	"fmt"

	"github.com/cocoonstack/cocoon/config"
	"github.com/cocoonstack/cocoon/extend/netresize"
	"github.com/cocoonstack/cocoon/types"
)

const (
	cloudimgGrowHint = "growpart /dev/vda 1 && resize2fs /dev/vda1"
	pciRescanHint    = "echo 1 > /sys/bus/pci/rescan"
	pciNICRemoveHint = "echo 1 > /sys/class/net/eth%d/device/../remove"
	// pciDiskRemoveHint: the block name is only known inside the guest, so the placeholder stays.
	pciDiskRemoveHint = "echo 1 > /sys/block/<vdX>/device/../remove"
)

type VMWithHints struct {
	*types.VM
	Hints []string `json:"hints,omitempty"`
}

func IsFirecracker(typ string) bool {
	return typ == string(config.HypervisorFirecracker)
}

// resizeHints has no command for Windows: growing C: takes the manual steps in docs/windows.md.
func resizeHints(before, after *types.VM) []string {
	if after.Config.Windows || after.Config.ImageType != types.ImageTypeCloudImg || after.Config.Storage <= before.Config.Storage {
		return nil
	}
	return []string{cloudimgGrowHint}
}

func fcNetHints(res netresize.Result) []string {
	var hints []string
	if len(res.Added) > 0 {
		hints = append(hints, pciRescanHint)
	}
	for _, nic := range res.Removed {
		hints = append(hints, fmt.Sprintf(pciNICRemoveHint, nic.Index))
	}
	return hints
}
