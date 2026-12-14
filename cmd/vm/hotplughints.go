package vm

import "fmt"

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
