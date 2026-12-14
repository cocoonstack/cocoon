package core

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

func TestCompleteCreateConfig(t *testing.T) {
	valid := types.VMConfig{Image: "ghcr.io/foo/ubuntu:24.04", CPU: 1, Memory: 1 << 30, Storage: 10 << 30}
	tests := []struct {
		name     string
		change   func(*types.VMConfig)
		wantName string
		wantErr  string
	}{
		{name: "the name comes from the image", wantName: "cocoon-foo-ubuntu-24.04"},
		{name: "a given name is kept", change: func(c *types.VMConfig) { c.Name = "kept" }, wantName: "kept"},
		{name: "a config out of range", change: func(c *types.VMConfig) { c.Memory = 1 << 20 }, wantErr: "--memory"},
		{name: "cgroup knobs out of range", change: func(c *types.VMConfig) { c.CPUWeight = 20000 }, wantErr: "20000"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			cfg := valid
			cfg.DataDisks = []types.DataDiskSpec{{Size: 1 << 30}}
			if tt.change != nil {
				tt.change(&cfg)
			}
			err := completeCreateConfig(&cfg)
			if tt.wantErr != "" {
				if err == nil || !strings.Contains(err.Error(), tt.wantErr) {
					t.Fatalf("err = %v, want one naming %s", err, tt.wantErr)
				}
				return
			}
			if err != nil {
				t.Fatalf("completeCreateConfig: %v", err)
			}
			if cfg.Name != tt.wantName || cfg.DataDisks[0].Name != "data1" {
				t.Errorf("name = %q, data disk = %q, want %q and data1", cfg.Name, cfg.DataDisks[0].Name, tt.wantName)
			}
		})
	}
}
