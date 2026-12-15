package vm

import (
	"cmp"
	"fmt"
	"os"
	"slices"
	"strings"

	"github.com/spf13/cobra"

	"github.com/cocoonstack/cocoon/api"
	"github.com/cocoonstack/cocoon/cmd/cliutil"
	"github.com/cocoonstack/cocoon/config"
	"github.com/cocoonstack/cocoon/hypervisor"
	"github.com/cocoonstack/cocoon/hypervisor/cloudhypervisor"
	"github.com/cocoonstack/cocoon/hypervisor/firecracker"
	"github.com/cocoonstack/cocoon/types"
)

func (h Handler) Debug(cmd *cobra.Command, args []string) error {
	ctx, conf := h.Init(cmd)

	req, err := createRequestFromFlags(cmd, args[0])
	if err != nil {
		return err
	}
	typ, vmCfg := cmp.Or(req.Hypervisor, conf.Hypervisor()), req.VMConfig()
	storageConfigs, boot, err := api.ResolveCreateImage(ctx, conf, typ, vmCfg)
	if err != nil {
		return err
	}
	if len(vmCfg.DataDisks) > 0 {
		fmt.Fprintln(os.Stderr, "warning: --data-disk is ignored in debug mode (debug only prints the hypervisor launch command; data disks need PrepareDataDisks to materialize)")
	}
	if set := changedFlags(cmd, "nics", "queue-size", "network", "bridge", "cpu-weight", "cpu-quota-us", "cpu-period-us", "cpu-burst-us", "cpuset-cpus"); len(set) > 0 {
		fmt.Fprintf(os.Stderr, "warning: %s ignored in debug mode (debug only prints the hypervisor launch command; NICs need a prepared netns and TAP, cgroup knobs are applied by cocoon at launch)\n", strings.Join(set, "/"))
	}
	fmt.Fprintln(os.Stderr, "note: the printed command omits the agent vsock, cocoon's max-vcpu and console wiring, and any cidata disk; vm exec and cloud-init do not reach a VM launched from it")

	if typ == config.HypervisorFirecracker {
		if set := changedFlags(cmd, "max-cpu", "balloon", "cow", "ch"); len(set) > 0 {
			fmt.Fprintf(os.Stderr, "warning: %s ignored with --fc (Cloud Hypervisor debug flags)\n", strings.Join(set, "/"))
		}
		if err := firecracker.EnsureVmlinuxBoot(boot); err != nil {
			return err
		}
		printFCDebug(storageConfigs, boot, vmCfg, conf.FCBinary)
		return nil
	}

	printCHDebug(cmd, conf.CHBinary, storageConfigs, boot, vmCfg)
	return nil
}

func printFCDebug(configs []*types.StorageConfig, boot *types.BootConfig, vmCfg *types.VMConfig, fcBin string) {
	cowPath := fmt.Sprintf("cow-%s.raw", vmCfg.Name)
	memMiB := int(vmCfg.Memory >> 20)

	cmdline := firecracker.DebugCmdline(configs, vmCfg.Name)

	printPrepareCOWDisk(vmCfg.Storage>>30, cowPath)

	fmt.Printf("# Launch Firecracker: %s (image: %s)\n", vmCfg.Name, vmCfg.Image)
	pciFlag := ""
	if vmCfg.PCI {
		pciFlag = " --enable-pci"
	}
	fmt.Printf("%s --api-sock /tmp/fc-%s.sock --id %s%s\n", fcBin, vmCfg.Name, vmCfg.Name, pciFlag)
	fmt.Println()

	fmt.Println("# Configure via REST API (use curl or similar):")
	sock := fmt.Sprintf("/tmp/fc-%s.sock", vmCfg.Name)

	fmt.Println("# 1. Machine config")
	fmt.Printf("curl --unix-socket %s -X PUT http://localhost/machine-config \\\n", sock)
	fmt.Printf("  -d '{\"vcpu_count\": %d, \"mem_size_mib\": %d}'\n", vmCfg.CPU, memMiB)
	fmt.Println()

	fmt.Println("# 2. Boot source")
	fmt.Printf("curl --unix-socket %s -X PUT http://localhost/boot-source \\\n", sock)
	fmt.Printf("  -d '{\"kernel_image_path\": \"%s\", \"initrd_path\": \"%s\", \"boot_args\": \"%s\"}'\n",
		boot.KernelPath, boot.InitrdPath, cmdline)
	fmt.Println()

	fmt.Println("# 3. Drives")
	for i, sc := range configs {
		fmt.Printf("curl --unix-socket %s -X PUT http://localhost/drives/drive_%d \\\n", sock, i)
		fmt.Printf("  -d '{\"drive_id\": \"drive_%d\", \"path_on_host\": \"%s\", \"is_root_device\": false, \"is_read_only\": %t}'\n",
			i, sc.Path, sc.RO)
	}
	fmt.Printf("curl --unix-socket %s -X PUT http://localhost/drives/drive_%d \\\n", sock, len(configs))
	fmt.Printf("  -d '{\"drive_id\": \"drive_%d\", \"path_on_host\": \"%s\", \"is_root_device\": false, \"is_read_only\": false}'\n",
		len(configs), cowPath)
	fmt.Println()

	if size, ok := hypervisor.BalloonSize(vmCfg.Config); ok {
		fmt.Println("# 4. Balloon")
		fmt.Printf("curl --unix-socket %s -X PUT http://localhost/balloon \\\n", sock)
		fmt.Printf("  -d '{\"amount_mib\": %d, \"deflate_on_oom\": true, \"free_page_reporting\": true}'\n", size>>20)
		fmt.Println()
	}

	fmt.Println("# 5. Start")
	fmt.Printf("curl --unix-socket %s -X PUT http://localhost/actions \\\n", sock)
	fmt.Println("  -d '{\"action_type\": \"InstanceStart\"}'")
}

func printCHDebug(cmd *cobra.Command, chBin string, configs []*types.StorageConfig, boot *types.BootConfig, vmCfg *types.VMConfig) {
	cowPath := cliutil.FlagStr(cmd, "cow")
	chBin = cmp.Or(cliutil.FlagStr(cmd, "ch"), chBin)
	cpu := vmCfg.CPU
	diskQueueSize := vmCfg.DiskQueueSize
	noDirectIO := vmCfg.NoDirectIO

	if hypervisor.IsDirectBoot(boot) {
		cowPath = cmp.Or(cowPath, fmt.Sprintf("cow-%s.raw", vmCfg.Name))
		debugConfigs := slices.Concat(configs, []*types.StorageConfig{
			{Path: cowPath, RO: false, Serial: hypervisor.CowSerial},
		})
		diskArgs := cloudhypervisor.DebugDiskCLIArgs(debugConfigs, cpu, diskQueueSize, noDirectIO)
		cmdline := cloudhypervisor.DebugCmdline(configs, vmCfg.Name)

		printPrepareCOWDisk(vmCfg.Storage>>30, cowPath)
		fmt.Printf("# Launch VM: %s (image: %s, boot: direct kernel)\n", vmCfg.Name, vmCfg.Image)
		fmt.Printf("%s \\\n", chBin)
		if boot.FirmwarePath != "" {
			fmt.Printf("  --firmware %s \\\n", boot.FirmwarePath)
			fmt.Printf("  --fw-cfg-config %s \\\n", cloudhypervisor.FwCfgKernelBootArg)
		}
		fmt.Printf("  --kernel %s \\\n", boot.KernelPath)
		fmt.Printf("  --initramfs %s \\\n", boot.InitrdPath)
		fmt.Print("  --disk")
		for _, d := range diskArgs {
			fmt.Printf(" \\\n    \"%s\"", d)
		}
		fmt.Print(" \\\n")
		fmt.Printf("  --cmdline \"%s\" \\\n", cmdline)
	} else {
		cowPath = cmp.Or(cowPath, fmt.Sprintf("cow-%s.qcow2", vmCfg.Name))
		basePath := configs[0].Path
		fmt.Println("# Prepare COW overlay")
		fmt.Printf("qemu-img create -f qcow2 -F qcow2 -b %s %s\n", basePath, cowPath)
		if vmCfg.Storage > 0 {
			fmt.Printf("qemu-img resize %s %dG\n", cowPath, vmCfg.Storage>>30)
		}
		fmt.Println()
		fmt.Printf("# Launch VM: %s (image: %s, boot: UEFI firmware)\n", vmCfg.Name, vmCfg.Image)
		fmt.Printf("%s \\\n", chBin)
		fmt.Printf("  --firmware %s \\\n", boot.FirmwarePath)
		fmt.Print("  --disk \\\n")
		diskArgs := cloudhypervisor.DebugDiskCLIArgs([]*types.StorageConfig{{Path: cowPath, RO: false}}, cpu, diskQueueSize, noDirectIO)
		fmt.Printf("    \"%s\" \\\n", diskArgs[0])
	}
	printCommonCHArgs(cmd, vmCfg)
}

func printPrepareCOWDisk(sizeGB int64, path string) {
	fmt.Println("# Prepare COW disk")
	fmt.Printf("truncate -s %dG %s\n", sizeGB, path)
	fmt.Printf("mkfs.ext4 -F -m 0 -q -E lazy_itable_init=1,lazy_journal_init=1,discard %s\n", path)
	fmt.Println()
}

func printCommonCHArgs(cmd *cobra.Command, vmCfg *types.VMConfig) {
	balloon := cliutil.FlagInt(cmd, "balloon")
	// Runtime gating wins over --balloon, so the printed command matches what cocoon would launch.
	size, ok := hypervisor.BalloonSize(vmCfg.Config)
	switch {
	case !ok:
		balloon = 0
	case balloon == 0:
		balloon = int(size >> 20)
	}
	cpuExtra := ""
	if vmCfg.Windows {
		cpuExtra = ",kvm_hyperv=on"
	}
	fmt.Printf("  --cpus boot=%d,max=%d%s \\\n", vmCfg.CPU, max(cliutil.FlagInt(cmd, "max-cpu"), vmCfg.CPU), cpuExtra)
	fmt.Printf("  --memory %s \\\n", cloudhypervisor.DebugMemoryCLIArg(&vmCfg.Config))
	fmt.Print("  --rng src=/dev/urandom \\\n")
	if balloon > 0 {
		fmt.Printf("  --balloon size=%dM,deflate_on_oom=on,free_page_reporting=on \\\n", balloon)
	}
	if !vmCfg.NoWatchdog {
		fmt.Print("  --watchdog \\\n")
	}
	fmt.Println("  --serial tty --console off")
}

func changedFlags(cmd *cobra.Command, names ...string) []string {
	var set []string
	for _, n := range names {
		if cmd.Flags().Changed(n) {
			set = append(set, "--"+n)
		}
	}
	return set
}
