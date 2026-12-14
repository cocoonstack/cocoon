package vm

import (
	"reflect"
	"testing"

	cmdcore "github.com/cocoonstack/cocoon/cmd/core"
	"github.com/cocoonstack/cocoon/types"
)

func TestVMConfigFromFlagsReadsEveryFlag(t *testing.T) {
	create := vmSubcommand(t, Handler{}, "create", "--name", "v", "--cpu", "3", "--memory", "2G", "--storage", "20G", "--queue-size", "1024", "--disk-queue-size", "256",
		"--network", "net", "--no-direct-io", "--no-watchdog", "--no-balloon", "--windows", "--shared-memory", "--hugepages", "--mergeable", "--pci",
		"--cpu-weight", "10", "--cpu-quota-us", "150000", "--cpu-period-us", "50000", "--cpu-burst-us", "20000", "--cpuset-cpus", "0-3", "--user", "u", "--password", "p", "--data-disk", "size=1G,name=d")
	got, err := vmConfigFromFlags(create, "img")
	if err != nil {
		t.Fatalf("vmConfigFromFlags: %v", err)
	}
	want := types.VMConfig{
		Name: "v", CPU: 3, Memory: 2 << 30, Storage: 20 << 30, QueueSize: 1024, DiskQueueSize: 256, Image: "img", Network: "net",
		NoDirectIO: true, NoWatchdog: true, NoBalloon: true, Windows: true, SharedMemory: true, HugePages: true, Mergeable: true, PCI: true,
		CPUWeight: 10, CPUQuotaUs: 150000, CPUPeriodUs: 50000, CPUBurstUs: 20000, CPUSetCPUs: "0-3", User: "u", Password: "p",
		DataDisks: []types.DataDiskSpec{{Size: 1 << 30, Name: "d"}},
	}
	if !reflect.DeepEqual(*got, want) {
		t.Errorf("config = %+v, want %+v", *got, want)
	}
}

func TestCloneRequestFromFlagsReadsEveryFlag(t *testing.T) {
	clone := vmSubcommand(t, Handler{}, "clone", "--name", "c", "--queue-size", "1024", "--disk-queue-size", "256", "--network", "net", "--bridge", "br0", "--pull",
		"--no-direct-io=false", "--nics", "0", "--restore-mode", "copy", "--data-disk", "size=1G,name=d",
		"--cpu-weight", "10", "--cpu-quota-us", "150000", "--cpu-period-us", "50000", "--cpu-burst-us", "20000", "--cpuset-cpus", "0-3")
	got, err := cloneRequestFromFlags(clone)
	if err != nil {
		t.Fatalf("cloneRequestFromFlags: %v", err)
	}
	want := cmdcore.CloneRequest{
		Name: "c", QueueSize: 1024, DiskQueueSize: 256, Network: "net", Bridge: "br0", NICs: new(0), NoDirectIO: new(false),
		DataDisks: []types.DataDiskSpec{{Size: 1 << 30, Name: "d"}}, RestoreMode: "copy",
		CPUWeight: 10, CPUQuotaUs: 150000, CPUPeriodUs: 50000, CPUBurstUs: 20000, CPUSetCPUs: "0-3", Pull: true,
	}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("request = %+v, want %+v", got, want)
	}
}

func TestCloneRequestFromFlagsKeepsTheSnapshotsValuesByDefault(t *testing.T) {
	got, err := cloneRequestFromFlags(vmSubcommand(t, Handler{}, "clone"))
	if err != nil {
		t.Fatalf("cloneRequestFromFlags: %v", err)
	}
	if got.NICs != nil || got.NoDirectIO != nil {
		t.Errorf("NICs = %v, NoDirectIO = %v without their flags, want nil", got.NICs, got.NoDirectIO)
	}
}
