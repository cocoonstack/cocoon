package vm

import "fmt"

// pciDiskRemoveHint: the block name is only known inside the guest, so the placeholder stays.
const pciDiskRemoveHint = "echo 1 > /sys/block/<vdX>/device/../remove"

func printGuestHints(hints []string) {
	if len(hints) == 0 {
		return
	}
	fmt.Println()
	fmt.Println("Run inside the guest if Firecracker plugs devices onto the root bus (a root-port build needs no step):")
	fmt.Println()
	for _, h := range hints {
		fmt.Printf("  %s\n", h)
	}
	fmt.Println()
}
