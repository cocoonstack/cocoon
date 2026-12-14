package core

import (
	"fmt"

	"github.com/cocoonstack/cocoon/config"
	"github.com/cocoonstack/cocoon/extend/netresize"
)

const (
	PCIRescanHint    = "echo 1 > /sys/bus/pci/rescan"
	pciNICRemoveHint = "echo 1 > /sys/class/net/eth%d/device/../remove"
)

func IsFirecracker(typ string) bool {
	return typ == string(config.HypervisorFirecracker)
}

func fcNetHints(res netresize.Result) []string {
	var hints []string
	if len(res.Added) > 0 {
		hints = append(hints, PCIRescanHint)
	}
	for _, nic := range res.Removed {
		hints = append(hints, fmt.Sprintf(pciNICRemoveHint, nic.Index))
	}
	return hints
}
