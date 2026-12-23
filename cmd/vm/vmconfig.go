package vm

import (
	"fmt"

	"github.com/spf13/cobra"

	"github.com/cocoonstack/cocoon/api"
	"github.com/cocoonstack/cocoon/cmd/cliutil"
	"github.com/cocoonstack/cocoon/config"
	"github.com/cocoonstack/cocoon/types"
)

func createRequestFromFlags(cmd *cobra.Command, image string) (api.CreateRequest, error) {
	memBytes, err := cliutil.FlagSize(cmd, "memory")
	if err != nil {
		return api.CreateRequest{}, err
	}
	storBytes, err := cliutil.FlagSize(cmd, "storage")
	if err != nil {
		return api.CreateRequest{}, err
	}

	dataDisks, err := parseDataDiskFlags(cliutil.FlagStrings(cmd, "data-disk"))
	if err != nil {
		return api.CreateRequest{}, err
	}

	req := api.CreateRequest{
		Image:         image,
		Name:          cliutil.FlagStr(cmd, "name"),
		CPU:           cliutil.FlagInt(cmd, "cpu"),
		Memory:        memBytes,
		Storage:       storBytes,
		NICs:          cliutil.FlagInt(cmd, "nics"),
		QueueSize:     cliutil.FlagInt(cmd, "queue-size"),
		DiskQueueSize: cliutil.FlagInt(cmd, "disk-queue-size"),
		CgroupKnobs:   cgroupKnobsFromFlags(cmd),
		Network:       cliutil.FlagStr(cmd, "network"),
		Bridge:        cliutil.FlagStr(cmd, "bridge"),
		User:          cliutil.FlagStr(cmd, "user"),
		Password:      cliutil.FlagStr(cmd, "password"),
		NoDirectIO:    cliutil.FlagBool(cmd, "no-direct-io"),
		NoWatchdog:    cliutil.FlagBool(cmd, "no-watchdog"),
		NoBalloon:     cliutil.FlagBool(cmd, "no-balloon"),
		Windows:       cliutil.FlagBool(cmd, "windows"),
		SharedMemory:  cliutil.FlagBool(cmd, "shared-memory"),
		HugePages:     cliutil.FlagBool(cmd, "hugepages"),
		Mergeable:     cliutil.FlagBool(cmd, "mergeable"),
		PCI:           cliutil.FlagBool(cmd, "pci"),
		DataDisks:     dataDisks,
	}
	if cmd.Flags().Changed("fc") {
		req.Hypervisor = config.HypervisorCloudHypervisor
		if cliutil.FlagBool(cmd, "fc") {
			req.Hypervisor = config.HypervisorFirecracker
		}
	}
	return req, nil
}

func cloneRequestFromFlags(cmd *cobra.Command) (api.CloneRequest, error) {
	dataDisks, err := parseDataDiskFlags(cliutil.FlagStrings(cmd, "data-disk"))
	if err != nil {
		return api.CloneRequest{}, err
	}
	req := api.CloneRequest{
		Name:          cliutil.FlagStr(cmd, "name"),
		QueueSize:     cliutil.FlagInt(cmd, "queue-size"),
		DiskQueueSize: cliutil.FlagInt(cmd, "disk-queue-size"),
		Network:       cliutil.FlagStr(cmd, "network"),
		Bridge:        cliutil.FlagStr(cmd, "bridge"),
		DataDisks:     dataDisks,
		RestoreMode:   cliutil.FlagStr(cmd, "restore-mode"),
		CgroupKnobs:   cgroupKnobsFromFlags(cmd),
		Pull:          cliutil.FlagBool(cmd, "pull"),
	}
	if cmd.Flags().Changed("nics") {
		req.NICs = new(cliutil.FlagInt(cmd, "nics"))
	}
	if cmd.Flags().Changed("no-direct-io") {
		req.NoDirectIO = new(cliutil.FlagBool(cmd, "no-direct-io"))
	}
	return req, nil
}

func cgroupKnobsFromFlags(cmd *cobra.Command) types.CgroupKnobs {
	return types.CgroupKnobs{
		CPUWeight:   cliutil.FlagInt(cmd, "cpu-weight"),
		CPUQuotaUs:  cliutil.FlagInt64(cmd, "cpu-quota-us"),
		CPUPeriodUs: cliutil.FlagInt64(cmd, "cpu-period-us"),
		CPUBurstUs:  cliutil.FlagInt64(cmd, "cpu-burst-us"),
		CPUSetCPUs:  cliutil.FlagStr(cmd, "cpuset-cpus"),
	}
}

func parseDataDiskFlags(raw []string) ([]types.DataDiskSpec, error) {
	specs := make([]types.DataDiskSpec, 0, len(raw))
	for _, s := range raw {
		spec, err := types.ParseDataDiskSpec(s)
		if err != nil {
			return nil, fmt.Errorf("--data-disk: %w", err)
		}
		specs = append(specs, spec)
	}
	return specs, nil
}
