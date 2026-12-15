package api

import (
	"errors"
	"os"
	"reflect"
	"strings"
	"testing"

	"github.com/cocoonstack/cocoon/config"
	"github.com/cocoonstack/cocoon/types"
	"github.com/cocoonstack/cocoon/utils"
)

func TestCreateRequestVMConfigKeepsEveryField(t *testing.T) {
	req := CreateRequest{
		Image: "img", Name: "v", CPU: 3, Memory: 2 << 30, Storage: 20 << 30, QueueSize: 1024, DiskQueueSize: 256,
		CPUWeight: 10, CPUQuotaUs: 150000, CPUPeriodUs: 50000, CPUBurstUs: 20000, CPUSetCPUs: "0-3",
		Network: "net", User: "u", Password: "p",
		NoDirectIO: true, NoWatchdog: true, NoBalloon: true, Windows: true, SharedMemory: true, HugePages: true, Mergeable: true, PCI: true,
		DataDisks: []types.DataDiskSpec{{Size: 1 << 30, Name: "d"}},
	}
	want := types.VMConfig{
		Name: "v", CPU: 3, Memory: 2 << 30, Storage: 20 << 30, QueueSize: 1024, DiskQueueSize: 256, Image: "img", Network: "net",
		NoDirectIO: true, NoWatchdog: true, NoBalloon: true, Windows: true, SharedMemory: true, HugePages: true, Mergeable: true, PCI: true,
		CPUWeight: 10, CPUQuotaUs: 150000, CPUPeriodUs: 50000, CPUBurstUs: 20000, CPUSetCPUs: "0-3", User: "u", Password: "p",
		DataDisks: []types.DataDiskSpec{{Size: 1 << 30, Name: "d"}},
	}
	if got := req.VMConfig(); !reflect.DeepEqual(*got, want) {
		t.Errorf("VMConfig = %+v, want %+v", *got, want)
	}
}

func TestCreateUsesTheConfiguredHypervisorUnlessTheRequestNamesOne(t *testing.T) {
	conf := &config.Config{UseFirecracker: true}
	tests := []struct {
		name string
		typ  config.HypervisorType
		want string
	}{
		{"the configured one", "", "--fc and --windows are mutually exclusive"},
		{"the request's", config.HypervisorCloudHypervisor, "--pci is Firecracker only"},
		{"an unknown one", "qemu", `unknown hypervisor "qemu"`},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			_, _, err := createVM(t.Context(), conf, CreateRequest{Hypervisor: tt.typ, Image: "img", Name: "v", CPU: 1, Memory: 1 << 30, Storage: 10 << 30, Windows: true, PCI: true})
			if !errors.Is(err, utils.ErrInvalid) || !strings.Contains(err.Error(), tt.want) {
				t.Fatalf("createVM = %v, want ErrInvalid with %q", err, tt.want)
			}
		})
	}
}

func TestValidateBackendFlagsRejectsPCIOnCloudHypervisor(t *testing.T) {
	vmCfg := &types.VMConfig{PCI: true}
	if err := validateBackendFlags(config.HypervisorCloudHypervisor, vmCfg); !errors.Is(err, utils.ErrInvalid) || !strings.Contains(err.Error(), "--pci") {
		t.Fatalf("err = %v, want a --pci rejection", err)
	}
	if err := validateBackendFlags(config.HypervisorFirecracker, vmCfg); err != nil {
		t.Fatalf("Firecracker rejects --pci: %v", err)
	}
}

func TestValidateBackendFlagsRejectsFirecrackerIncompatibleConfig(t *testing.T) {
	tests := []struct {
		name string
		cfg  types.Config
		want string
	}{
		{"windows", types.Config{Windows: true}, "--windows"},
		{"shared memory", types.Config{SharedMemory: true}, "--shared-memory"},
		{"hugepages", types.Config{HugePages: true}, "--hugepages"},
		{"mergeable", types.Config{Mergeable: true}, "--mergeable"},
		{"no watchdog", types.Config{NoWatchdog: true}, "--no-watchdog"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			err := validateBackendFlags(config.HypervisorFirecracker, &types.VMConfig{Config: tt.cfg})
			if !errors.Is(err, utils.ErrInvalid) || !strings.Contains(err.Error(), tt.want) {
				t.Fatalf("err = %v, want a %q rejection", err, tt.want)
			}
		})
	}
}

func TestValidateBootCompatRequiresDirectBootOnFirecracker(t *testing.T) {
	if err := validateBootCompat(config.HypervisorFirecracker, &types.VMConfig{}, &types.BootConfig{}); !errors.Is(err, utils.ErrInvalid) || !strings.Contains(err.Error(), "--fc") {
		t.Fatalf("err = %v, want an --fc rejection", err)
	}
	windows := &types.VMConfig{Windows: true}
	if err := validateBootCompat(config.HypervisorCloudHypervisor, windows, &types.BootConfig{KernelPath: "/k"}); !errors.Is(err, utils.ErrInvalid) || !strings.Contains(err.Error(), "--windows") {
		t.Fatalf("err = %v, want a --windows rejection", err)
	}
	if err := validateBootCompat(config.HypervisorFirecracker, &types.VMConfig{}, &types.BootConfig{KernelPath: "/k"}); err != nil {
		t.Fatalf("direct boot rejected: %v", err)
	}
}

func TestCreateRefusesTheRequestBeforeItTouchesTheHost(t *testing.T) {
	_, _, err := createVM(t.Context(), &config.Config{}, CreateRequest{NICs: -1})
	if !errors.Is(err, utils.ErrInvalid) || err.Error() != "--nics must be non-negative, got -1" {
		t.Fatalf("createVM = %v, want the --nics rejection", err)
	}
	_, _, err = createVM(t.Context(), &config.Config{}, CreateRequest{Network: "net", Bridge: "br0"})
	if !errors.Is(err, utils.ErrInvalid) || err.Error() != "--network and --bridge are mutually exclusive" {
		t.Fatalf("createVM = %v, want the --network/--bridge rejection", err)
	}
	_, _, err = initNetwork(t.Context(), &config.Config{}, "vm1", 1, &types.VMConfig{}, "cocoon-no-such-br", false)
	if !errors.Is(err, utils.ErrInvalid) || !strings.Contains(err.Error(), "init network: init bridge network: ") {
		t.Fatalf("initNetwork = %v, want the bridge rejection", err)
	}
}

func TestCreateRefusesADataDiskNameThatLeavesTheRunDir(t *testing.T) {
	conf := testConf(t)
	_, err := CreateVM(t.Context(), conf, CreateRequest{
		Name: "v", Image: "ubuntu:24.04", CPU: 1, Memory: 1 << 30, Storage: 10 << 30,
		DataDisks: []types.DataDiskSpec{{Size: 1 << 30, Name: "x/../../other/data-db"}},
	})
	if want := `--data-disk: invalid name "x/../../other/data-db"`; !errors.Is(err, utils.ErrInvalid) || err.Error() != want {
		t.Fatalf("CreateVM = %v, want ErrInvalid with %q", err, want)
	}
	if left, err := os.ReadDir(conf.RootDir); err != nil || len(left) != 0 {
		t.Fatalf("the refused create left %v under the root (%v)", left, err)
	}
}
