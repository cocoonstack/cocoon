// Package vm defines the cocoon vm commands.
package vm

import (
	"fmt"

	"github.com/spf13/cobra"

	"github.com/cocoonstack/cocoon/api"
	"github.com/cocoonstack/cocoon/cmd/cliutil"
)

const (
	useAttachVM = "attach VM"
	useDetachVM = "detach VM"
)

type runFunc func(*cobra.Command, []string) error

func Command(h Handler) *cobra.Command {
	vmCmd := cliutil.GroupCommand("vm", "Manage virtual machines")

	createCmd := &cobra.Command{
		Use:   "create [flags] IMAGE",
		Short: "Create a VM from an image",
		Args:  cobra.ExactArgs(1),
		RunE:  h.Create,
	}
	addVMFlags(createCmd)
	cliutil.AddOutputFlag(createCmd)

	runCmd := &cobra.Command{
		Use:   "run [flags] IMAGE",
		Short: "Create and start a VM from an image",
		Args:  cobra.ExactArgs(1),
		RunE:  h.Run,
	}
	addVMFlags(runCmd)
	cliutil.AddOutputFlag(runCmd)

	cloneCmd := &cobra.Command{
		Use:   "clone [flags] [SNAPSHOT]",
		Short: "Clone a new VM from a snapshot (or a directory via --from-dir)",
		Args:  cobra.MaximumNArgs(1),
		RunE:  h.Clone,
	}
	addCloneFlags(cloneCmd)
	cliutil.AddOutputFlag(cloneCmd)

	startCmd := &cobra.Command{
		Use:   "start VM [VM...]",
		Short: "Start created/stopped VM(s); resume a VM a killed capture left paused",
		Args:  cobra.MinimumNArgs(1),
		RunE:  h.Start,
	}
	cliutil.AddOutputFlag(startCmd)

	stopCmd := &cobra.Command{
		Use:   "stop VM [VM...]",
		Short: "Stop running VM(s)",
		Args:  cobra.MinimumNArgs(1),
		RunE:  h.Stop,
	}
	stopCmd.Flags().Bool("force", false, "force stop (skip the graceful shutdown: SIGTERM, then SIGKILL after the grace)")
	stopCmd.Flags().Bool("no-escalate", false, "leave a VM whose power-button press fails or that has not shut down by the timeout running and fail, instead of killing it")
	stopCmd.Flags().Int("timeout", 0, "ACPI shutdown timeout in seconds (0 = use config default)")
	cliutil.AddOutputFlag(stopCmd)

	listCmd := &cobra.Command{
		Use:     "list",
		Aliases: []string{"ls"},
		Short:   "List VMs with status",
		Args:    cobra.NoArgs,
		RunE:    h.Status,
	}
	cliutil.AddFormatFlag(listCmd)

	inspectCmd := &cobra.Command{
		Use:   "inspect VM",
		Short: "Show detailed VM info (JSON)",
		Args:  cobra.ExactArgs(1),
		RunE:  h.Inspect,
	}

	consoleCmd := &cobra.Command{
		Use:   "console VM",
		Short: "Attach interactive console to a running VM",
		Args:  cobra.ExactArgs(1),
		RunE:  h.Console,
	}
	consoleCmd.Flags().String("escape-char", "^]", "escape character (single char or ^X caret notation)")

	execCmd := &cobra.Command{
		Use:   "exec [flags] VM -- COMMAND [ARGS...]",
		Short: "Run a command inside a running VM via cocoon-agent (vsock)",
		Args:  cobra.MinimumNArgs(2),
		RunE:  h.Exec,
	}
	execCmd.Flags().StringArrayP("env", "e", nil, "extra env var KEY=VALUE (repeatable)")
	execCmd.Flags().BoolP("interactive", "i", false, "attach the caller's stdin to the command (otherwise stdin closes immediately)")

	reseedCmd := &cobra.Command{
		Use:   "reseed VM",
		Short: "Force a CRNG reseed inside the guest (fresh entropy over vsock)",
		Args:  cobra.ExactArgs(1),
		RunE:  h.Reseed,
	}
	reseedCmd.Flags().Bool("machine-id", false, "also regenerate /etc/machine-id (use after clone, not restore)")

	resizeCmd := &cobra.Command{
		Use:   "resize VM",
		Short: "Set a stopped VM's vCPUs, memory and COW disk size; its next start cold-boots at that size",
		Args:  cobra.ExactArgs(1),
		RunE:  h.Resize,
	}
	resizeCmd.Flags().Int("cpu", 0, "boot CPUs (default: keep)")
	resizeCmd.Flags().String("memory", "", "memory size (default: keep)")
	resizeCmd.Flags().String("storage", "", "COW disk size; it only grows (default: keep)")
	resizeCmd.MarkFlagsOneRequired("cpu", "memory", "storage")
	cliutil.AddOutputFlag(resizeCmd)

	logsCmd := &cobra.Command{
		Use:   "logs [flags] VM",
		Short: "Print the per-VM hypervisor log file",
		Args:  cobra.ExactArgs(1),
		RunE:  h.Logs,
	}
	logsCmd.Flags().BoolP("follow", "f", false, "stream new log lines as they are written")
	logsCmd.Flags().Int("tail", 0, "show only the last N lines (0 = all)")

	rmCmd := &cobra.Command{
		Use:   "rm [flags] VM [VM...]",
		Short: "Delete VM(s) (--force to stop running VMs first)",
		Args:  cobra.MinimumNArgs(1),
		RunE:  h.RM,
	}
	rmCmd.Flags().Bool("force", false, "force delete running VMs (no graceful shutdown: SIGTERM, then SIGKILL after the grace)")
	cliutil.AddOutputFlag(rmCmd)

	reconcileStaleCreateCmd := &cobra.Command{
		Use:   "reconcile-stale-create VM",
		Short: "Reclaim an ownerless creating placeholder (refuses while a create or clone is in flight)",
		Args:  cobra.ExactArgs(1),
		RunE:  h.ReconcileStaleCreate,
	}
	cliutil.AddOutputFlag(reconcileStaleCreateCmd)

	restoreCmd := &cobra.Command{
		Use:   "restore [flags] VM [SNAPSHOT]",
		Short: "Restore a running, stopped or error VM to a previous snapshot (or a directory via --from-dir)",
		Args:  cobra.RangeArgs(1, 2),
		PreRunE: func(cmd *cobra.Command, _ []string) error {
			if cliutil.FlagBool(cmd, "force") && cliutil.FlagStr(cmd, "from-dir") == "" {
				return fmt.Errorf("--force only applies with --from-dir")
			}
			return nil
		},
		RunE: h.Restore,
	}
	addRestoreModeFlag(restoreCmd)
	restoreCmd.Flags().String("from-dir", "", "restore from a snapshot directory (must contain snapshot.json) instead of the local snapshot DB; mutually exclusive with positional SNAPSHOT")
	restoreCmd.Flags().Bool("force", false, "skip the snapshot-belongs-to-VM check (only meaningful with --from-dir; risk of restoring to an unrelated lineage)")
	cliutil.AddOutputFlag(restoreCmd)

	hibernateCmd := &cobra.Command{
		Use:   "hibernate [flags] VM",
		Short: "Atomically snapshot a running VM and stop it (resume with vm restore)",
		Args:  cobra.ExactArgs(1),
		RunE:  h.Hibernate,
	}
	cliutil.AddSnapshotNameFlags(hibernateCmd)
	cliutil.AddOutputFlag(hibernateCmd)

	debugCmd := &cobra.Command{
		Use:   "debug [flags] IMAGE",
		Short: "Generate hypervisor launch command (dry run)",
		Args:  cobra.ExactArgs(1),
		RunE:  h.Debug,
	}
	addVMFlags(debugCmd)
	debugCmd.Flags().Int("max-cpu", 8, "max CPUs")
	debugCmd.Flags().Int("balloon", 0, "balloon size in MB (0 = auto)")
	debugCmd.Flags().String("cow", "", "COW disk path")
	debugCmd.Flags().String("ch", "", "cloud-hypervisor binary path (default: ch_binary from the config)")

	statusCmd := &cobra.Command{
		Use:   "status [VM...]",
		Short: "Show VM status; --watch for refresh loop, --event for streaming",
		RunE:  h.Status,
	}
	statusCmd.Flags().IntP("interval", "n", 5, "poll interval in seconds (only with --watch or --event)")
	statusCmd.Flags().BoolP("watch", "w", false, "refresh-loop mode (full-screen redraw each tick); omit for one-shot snapshot")
	statusCmd.Flags().Bool("event", false, "event stream mode (append changes instead of refreshing); implies polling")
	cliutil.AddFormatFlag(statusCmd)

	vmCmd.AddCommand(
		createCmd,
		runCmd,
		cloneCmd,
		startCmd,
		stopCmd,
		listCmd,
		inspectCmd,
		consoleCmd,
		execCmd,
		reseedCmd,
		resizeCmd,
		logsCmd,
		rmCmd,
		reconcileStaleCreateCmd,
		restoreCmd,
		hibernateCmd,
		debugCmd,
		statusCmd,
		buildFsCommand(h),
		buildDeviceCommand(h),
		buildDiskCommand(h),
		requiredIntCommand("net VM", "Resize a running VM's NIC count (CH, or FC created with --pci); quiesce in-guest NIC state before reducing",
			"nics", "target NIC count (required, >= 0)", h.NetResize),
		buildBalloonCommand(h),
		requiredIntCommand("cgroup VM", "Set a VM's cgroup cpu.weight: at once on a running VM, at the next launch on a stopped one",
			"cpu-weight", "cgroup cpu.weight, 1..10000 (required; 0 = vCPU count)", h.Cgroup),
		buildMigrateCommand(h),
	)
	return vmCmd
}

func buildBalloonCommand(h Handler) *cobra.Command {
	cmd := &cobra.Command{
		Use:   "balloon VM SIZE",
		Short: "Set a running VM's balloon target: NN% of guest memory or a byte size; returns before the guest settles",
		Args:  cobra.ExactArgs(2),
		RunE:  h.Balloon,
	}
	cliutil.AddOutputFlag(cmd)
	return cmd
}

func buildMigrateCommand(h Handler) *cobra.Command {
	parent := cliutil.GroupCommand("migrate", "Capture a running VM in rounds and restore it on another node (CH only)")

	capture := &cobra.Command{
		Use:   "capture VM",
		Short: "Start a series with a full baseline, or add a delta to one with --series",
		Args:  cobra.ExactArgs(1),
		RunE:  h.MigrateCapture,
	}
	capture.Flags().String("series", "", "series to add a delta to (empty = start a new series)")
	capture.Flags().Bool("final", false, "leave the guest paused after this delta; needs --series")
	cliutil.AddOutputFlag(capture)

	receive := &cobra.Command{
		Use:   "receive --from-dir DIR",
		Short: "Restore a transferred series into a new VM with its guest paused; vm start resumes it",
		Args:  cobra.NoArgs,
		RunE:  h.MigrateReceive,
	}
	addCloneBaseFlags(receive)
	receive.Flags().String("from-dir", "", "directory holding the transferred series (required)")
	receive.Flags().String("id", "", "VM ID (default: generated)")
	_ = receive.MarkFlagRequired("from-dir")
	cliutil.AddOutputFlag(receive)

	abort := &cobra.Command{
		Use:   "abort VM",
		Short: "End a series, resume the guest and delete the series directory",
		Args:  cobra.ExactArgs(1),
		RunE:  h.MigrateAbort,
	}
	abort.Flags().String("series", "", "series to abort (required)")
	_ = abort.MarkFlagRequired("series")

	parent.AddCommand(capture, receive, abort)
	return parent
}

func buildDiskCommand(h Handler) *cobra.Command {
	parent := cliutil.GroupCommand("disk", "Attach/detach an extra raw data disk to a running VM (CH, or FC created with --pci)")

	attach := &cobra.Command{
		Use:   useAttachVM,
		Short: "Hot-attach an existing raw disk file, or a private copy of a snapshot's COW disk (CH only), to a running VM",
		Args:  cobra.ExactArgs(1),
		RunE:  h.DiskAttach,
	}
	attach.Flags().String("path", "", "absolute path to an existing raw disk file (never deleted by cocoon)")
	attach.Flags().String("from-snapshot", "", "attach a read-write copy of this local snapshot's COW disk; the VM must run the snapshot's image")
	attach.Flags().String("from-dir", "", "attach a read-write copy of the COW disk in this export dir (snapshot.json + its disk_attach_files)")
	attach.Flags().String("name", "", "disk name: guest /dev/disk/by-id/virtio-<name> and the detach key (required with --path; a snapshot copy is named snap-<snapshot id prefix>)")
	attach.Flags().Bool("readonly", false, "attach read-only")
	attach.Flags().String("directio", "auto", "O_DIRECT for the disk: on|off|auto (off for files on tmpfs; CH only, ignored by FC)")
	attach.MarkFlagsOneRequired("path", "from-snapshot", "from-dir")
	attach.MarkFlagsMutuallyExclusive("path", "from-snapshot", "from-dir")
	attach.MarkFlagsMutuallyExclusive("name", "from-snapshot", "from-dir")
	attach.MarkFlagsMutuallyExclusive("readonly", "from-snapshot", "from-dir")
	attach.MarkFlagsMutuallyExclusive("directio", "from-snapshot", "from-dir")
	cliutil.AddOutputFlag(attach)

	detach := detachCommand("Detach a hot-attached disk from a running VM (keeps a --path backing file, removes a snapshot copy)", "name", "disk name used at attach (required)", h.DiskDetach)

	parent.AddCommand(attach, detach)
	return parent
}

func buildFsCommand(h Handler) *cobra.Command {
	parent := cliutil.GroupCommand("fs", "Attach/detach a vhost-user-fs share to a running VM (CH only)")

	attach := &cobra.Command{
		Use:   useAttachVM,
		Short: "Attach a vhost-user-fs device to a running VM",
		Args:  cobra.ExactArgs(1),
		RunE:  h.FsAttach,
	}
	attach.Flags().String("socket", "", "absolute path to a virtiofsd unix socket (required)")
	attach.Flags().String("tag", "", "guest mount tag (required; also detach key)")
	attach.Flags().Int("num-queues", 0, "request queues (0 = default 1)")
	attach.Flags().Int("queue-size", 0, "queue depth (0 = default 1024)")
	_ = attach.MarkFlagRequired("socket")
	_ = attach.MarkFlagRequired("tag")
	cliutil.AddOutputFlag(attach)

	detach := detachCommand("Detach a vhost-user-fs device from a running VM", "tag", "guest mount tag (required)", h.FsDetach)

	parent.AddCommand(attach, detach)
	return parent
}

func buildDeviceCommand(h Handler) *cobra.Command {
	parent := cliutil.GroupCommand("device", "Attach/detach a VFIO PCI passthrough device to a running VM (CH only)")

	attach := &cobra.Command{
		Use:   useAttachVM,
		Short: "Attach a VFIO PCI device to a running VM",
		Args:  cobra.ExactArgs(1),
		RunE:  h.DeviceAttach,
	}
	attach.Flags().String("pci", "", "BDF (01:00.0 / 0000:01:00.0) or sysfs path /sys/bus/pci/devices/<bdf>")
	attach.Flags().String("id", "", "optional device id; CH auto-generates if empty (must not start with cocoon-)")
	_ = attach.MarkFlagRequired("pci")
	cliutil.AddOutputFlag(attach)

	detach := detachCommand("Detach a VFIO PCI device from a running VM", "id", "device id returned by attach (required)", h.DeviceDetach)

	parent.AddCommand(attach, detach)
	return parent
}

func detachCommand(short, key, usage string, run runFunc) *cobra.Command {
	cmd := &cobra.Command{Use: useDetachVM, Short: short, Args: cobra.ExactArgs(1), RunE: run}
	cmd.Flags().String(key, "", usage)
	_ = cmd.MarkFlagRequired(key)
	cliutil.AddOutputFlag(cmd)
	return cmd
}

func requiredIntCommand(use, short, key, usage string, run runFunc) *cobra.Command {
	cmd := &cobra.Command{Use: use, Short: short, Args: cobra.ExactArgs(1), RunE: run}
	cmd.Flags().Int(key, 0, usage)
	_ = cmd.MarkFlagRequired(key)
	cliutil.AddOutputFlag(cmd)
	return cmd
}

func addVMFlags(cmd *cobra.Command) {
	d := api.DefaultCreateRequest()
	cmd.Flags().Bool("fc", false, "use Firecracker backend instead of Cloud Hypervisor (OCI images only)")
	cmd.Flags().String("name", "", "VM name")
	cmd.Flags().Int("cpu", d.CPU, "boot CPUs")
	cmd.Flags().String("memory", "1G", "memory size")
	cmd.Flags().String("storage", "10G", "COW disk size")
	cmd.Flags().Int("nics", d.NICs, "number of network interfaces (0 = no network); OCI images up to v0.7.7 configure only the last NIC")
	cmd.Flags().Int("queue-size", 0, "virtio-net ring depth per queue (0 = default 512; larger improves download throughput, smaller improves RPC latency; CH only, ignored by FC)")
	cmd.Flags().Int("disk-queue-size", 0, "virtio-blk ring depth per device (0 = default 512; CH only, ignored by FC)")
	cmd.Flags().Int("cpu-weight", 0, "cgroup cpu.weight, 1..10000 (0 = vCPU count)")
	addCPUBandwidthFlags(cmd)
	cmd.Flags().String("cpuset-cpus", "", "pin the VM to host cpus (kernel cpu-list, e.g. 0-3, or auto = the least-loaded cache domain at launch); non-work-conserving, empty = anywhere inside the cgroup_cpus fence")
	cmd.Flags().String("network", "", "CNI conflist name (empty = default); mutually exclusive with --bridge")
	cmd.Flags().String("bridge", "", "use TAP-on-bridge instead of CNI (value is bridge device, e.g. cni0); VM gets IP via DHCP from the bridge")
	cmd.MarkFlagsMutuallyExclusive("network", "bridge")
	cmd.Flags().String("user", d.User, "guest username for cloud-init (cloudimg only)")
	cmd.Flags().String("password", d.Password, "guest password for cloud-init (cloudimg only)")
	cmd.Flags().Bool("no-direct-io", false, "disable O_DIRECT on writable disks (use page cache instead; CH only)")
	cmd.Flags().Bool("no-watchdog", false, "omit the virtio watchdog device (CH only; use when the guest driver cannot safely handle reboot)")
	cmd.Flags().Bool("no-balloon", false, "omit the virtio-balloon device so the guest keeps its whole memory (default balloons 25%)")
	cmd.Flags().Bool("windows", false, "Windows guest (UEFI boot, kvm_hyperv=on, no cidata)")
	cmd.Flags().Bool("shared-memory", false, "enable CH memory shared=on; required to attach vhost-user-fs later (CH only, fixed for VM lifetime)")
	cmd.Flags().Bool("hugepages", false, "back guest memory with hugetlbfs (CH only, fixed for VM lifetime); snapshots of such a VM restore via eager copy, never mmap")
	cmd.Flags().Bool("mergeable", false, "mark guest memory MADV_MERGEABLE so host KSM can dedup it (CH only, fixed for VM lifetime); needs KSM enabled on the host, excludes --hugepages/--shared-memory")
	cmd.Flags().Bool("pci", false, "boot on the virtio-pci transport instead of MMIO (FC only, fixed for VM lifetime); prerequisite for device hot-plug, snapshots keep the transport")
	cmd.Flags().StringArray("data-disk", nil, "extra data disk: size=20G[,name=...][,fstype=ext4|none][,mount=/mnt/x][,directio=on|off|auto]; repeatable")
}

func addCloneFlags(cmd *cobra.Command) {
	addCloneBaseFlags(cmd)
	cmd.Flags().String("from-dir", "", "clone from a snapshot directory (must contain snapshot.json) instead of the local snapshot DB; mutually exclusive with positional SNAPSHOT")
	cmd.Flags().Int("nics", 0, "override NIC count (omit to inherit from snapshot; on Firecracker only for --pci snapshots)")
	cmd.Flags().StringArray("data-disk", nil, "create and hot-add an extra data disk to the clone: size=20G[,name=...][,fstype=ext4|none]; repeatable (CH, or FC --pci snapshots)")
}

// addCloneBaseFlags holds the clone flags that need no device op after restore: a device op resumes a received guest.
func addCloneBaseFlags(cmd *cobra.Command) {
	cmd.Flags().String("name", "", "VM name (default: cocoon-clone-<id>)")
	cmd.Flags().Int("queue-size", 0, "virtio-net ring depth per queue (0 = inherit from snapshot; CH only, ignored by FC)")
	cmd.Flags().Int("disk-queue-size", 0, "virtio-blk ring depth per device (0 = inherit from snapshot; CH only, ignored by FC)")
	cmd.Flags().Int("cpu-weight", 0, "cgroup cpu.weight, 1..10000 (0 = vCPU count; snapshot knobs are never inherited)")
	addCPUBandwidthFlags(cmd)
	cmd.Flags().String("cpuset-cpus", "", "pin the clone to host cpus (kernel cpu-list or auto; empty = anywhere inside the cgroup_cpus fence)")
	cmd.Flags().String("network", "", "CNI conflist name (empty = inherit from source VM)")
	cmd.Flags().String("bridge", "", "use TAP-on-bridge instead of CNI (value is bridge device, e.g. cni0)")
	cmd.MarkFlagsMutuallyExclusive("network", "bridge")
	cmd.Flags().Bool("no-direct-io", false, "disable O_DIRECT on writable disks (inherit from snapshot if not set; CH only)")
	addRestoreModeFlag(cmd)
	cmd.Flags().Bool("pull", false, "auto-pull base image if not found locally (for cross-node clone)")
}

func addCPUBandwidthFlags(cmd *cobra.Command) {
	cmd.Flags().Int64("cpu-quota-us", 0, "cgroup cpu.max quota in us per period (0 = vCPU count x period)")
	cmd.Flags().Int64("cpu-period-us", 0, "cgroup cpu.max period in us (0 = 100000)")
	cmd.Flags().Int64("cpu-burst-us", 0, "cgroup cpu.max.burst credit in us (0 = quota, -1 = none)")
}

func addRestoreModeFlag(cmd *cobra.Command) {
	cmd.Flags().String("restore-mode", "", "memory restore mode: copy|ondemand|mmap (CH only; default mmap for plain private-anon snapshots, else copy; hugepages/shared degrade mmap to copy with a warning)")
}
