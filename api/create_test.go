package api

import (
	"strings"
	"testing"

	"github.com/cocoonstack/cocoon/config"
	"github.com/cocoonstack/cocoon/types"
)

func TestValidateBackendFlagsRejectsPCIOnCloudHypervisor(t *testing.T) {
	vmCfg := &types.VMConfig{PCI: true}
	if err := validateBackendFlags(config.HypervisorCloudHypervisor, vmCfg); err == nil || !strings.Contains(err.Error(), "--pci") {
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
			if err == nil || !strings.Contains(err.Error(), tt.want) {
				t.Fatalf("err = %v, want a %q rejection", err, tt.want)
			}
		})
	}
}

func TestValidateBootCompatRequiresDirectBootOnFirecracker(t *testing.T) {
	if err := validateBootCompat(config.HypervisorFirecracker, &types.VMConfig{}, &types.BootConfig{}); err == nil || !strings.Contains(err.Error(), "--fc") {
		t.Fatalf("err = %v, want an --fc rejection", err)
	}
	if err := validateBootCompat(config.HypervisorFirecracker, &types.VMConfig{}, &types.BootConfig{KernelPath: "/k"}); err != nil {
		t.Fatalf("direct boot rejected: %v", err)
	}
}
