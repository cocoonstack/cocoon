package api

import (
	"errors"
	"strings"
	"testing"

	"github.com/cocoonstack/cocoon/config"
	"github.com/cocoonstack/cocoon/images"
	"github.com/cocoonstack/cocoon/types"
	"github.com/cocoonstack/cocoon/utils"
)

func TestRestoreModeIsCheckedAndKept(t *testing.T) {
	snapCfg := types.SnapshotConfig{CPU: 1, Memory: 1 << 30, Storage: 10 << 30}
	vm := &types.VM{Config: types.VMConfig{Name: "v", CPU: 1}}
	tests := []struct {
		name    string
		mode    string
		wantErr bool
	}{
		{name: "default empty", mode: ""},
		{name: "copy", mode: "copy"},
		{name: "ondemand", mode: "ondemand"},
		{name: "mmap", mode: "mmap"},
		{name: "invalid", mode: "lazy", wantErr: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			clone, cloneErr := cloneVMConfig(snapCfg, CloneRequest{RestoreMode: tt.mode})
			restore, restoreErr := restoreVMConfig(vm, snapCfg, tt.mode)
			if (cloneErr != nil) != tt.wantErr || (restoreErr != nil) != tt.wantErr {
				t.Fatalf("clone err = %v, restore err = %v, wantErr %v", cloneErr, restoreErr, tt.wantErr)
			}
			if tt.wantErr {
				if !errors.Is(cloneErr, utils.ErrInvalid) || !errors.Is(restoreErr, utils.ErrInvalid) {
					t.Fatalf("clone err = %v, restore err = %v, want ErrInvalid", cloneErr, restoreErr)
				}
				return
			}
			if clone.RestoreMode != tt.mode || restore.RestoreMode != tt.mode {
				t.Errorf("clone mode = %q, restore mode = %q, want %q", clone.RestoreMode, restore.RestoreMode, tt.mode)
			}
		})
	}
}

func TestRestoreVMConfigKeepsHostCPUPolicy(t *testing.T) {
	vm := &types.VM{Config: types.VMConfig{
		Name: "v",
		CPU:  1, CPUWeight: 25, CPUQuotaUs: 150000, CPUPeriodUs: 50000, CPUBurstUs: 10000, Network: "keepnet",
	}}
	snapCfg := types.SnapshotConfig{
		CPU: 2, Memory: 1 << 30, Storage: 10 << 30,
		CPUWeight: 9999, CPUQuotaUs: 999999, CPUPeriodUs: 100000, CPUBurstUs: 999999,
	}

	got, err := restoreVMConfig(vm, snapCfg, "")
	if err != nil {
		t.Fatalf("restoreVMConfig: %v", err)
	}
	if got.CPU != 2 {
		t.Errorf("CPU = %d, want snapshot's 2", got.CPU)
	}
	want := vm.Config
	if got.CPUWeight != want.CPUWeight || got.CPUQuotaUs != want.CPUQuotaUs ||
		got.CPUPeriodUs != want.CPUPeriodUs || got.CPUBurstUs != want.CPUBurstUs {
		t.Errorf("knobs = %d/%d/%d/%d, want the VM's %d/%d/%d/%d",
			got.CPUWeight, got.CPUQuotaUs, got.CPUPeriodUs, got.CPUBurstUs,
			want.CPUWeight, want.CPUQuotaUs, want.CPUPeriodUs, want.CPUBurstUs)
	}
	if got.Network != "keepnet" {
		t.Errorf("Network = %q, want the VM's", got.Network)
	}
}

func TestRestoreVMConfigRejectsKnobsUnfitForSnapshotCPU(t *testing.T) {
	vm := &types.VM{Config: types.VMConfig{
		Name: "v",
		CPU:  2, CPUBurstUs: 150000,
	}}
	snapCfg := types.SnapshotConfig{CPU: 1, Memory: 1 << 30, Storage: 10 << 30}

	if _, err := restoreVMConfig(vm, snapCfg, ""); !errors.Is(err, utils.ErrInvalid) {
		t.Fatalf("err = %v, want ErrInvalid: kept burst 150000 exceeds the 1-CPU derived quota 100000", err)
	}
}

func TestRestoreVMConfigRefusesANICCountMismatch(t *testing.T) {
	vm := &types.VM{Config: types.VMConfig{Name: "v", CPU: 1}, NetworkConfigs: []*types.NetworkConfig{{}}}
	snapCfg := types.SnapshotConfig{CPU: 1, Memory: 1 << 30, Storage: 10 << 30}
	if _, err := restoreVMConfig(vm, snapCfg, ""); !errors.Is(err, utils.ErrInvalid) || err.Error() != "nic count mismatch: vm has 1, snapshot has 0" {
		t.Fatalf("err = %v, want the NIC count rejection", err)
	}
}

func TestCloneVMConfigKnobsOverrideSnapshot(t *testing.T) {
	snapCfg := types.SnapshotConfig{
		CPU: 2, Memory: 1 << 30, Storage: 10 << 30,
		CPUWeight: 40, CPUQuotaUs: 200000, CPUBurstUs: 50000,
		NoWatchdog: true, NoBalloon: true, PCI: true,
	}

	tests := []struct {
		name           string
		knobs          types.CgroupKnobs
		wantWeight     int
		wantQuota      int64
		wantBurst      int64
		wantNoWatchdog bool
		wantErr        bool
	}{
		{name: "no knobs ignore snapshot knobs", wantWeight: 0, wantQuota: 0, wantBurst: 0, wantNoWatchdog: true},
		{name: "knobs set the clone's policy", knobs: types.CgroupKnobs{CPUWeight: 10, CPUBurstUs: 100000, CPUQuotaUs: 150000}, wantWeight: 10, wantQuota: 150000, wantBurst: 100000, wantNoWatchdog: true},
		{name: "invalid knob rejected", knobs: types.CgroupKnobs{CPUWeight: 20000}, wantErr: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := cloneVMConfig(snapCfg, CloneRequest{Name: "c", CgroupKnobs: tt.knobs})
			if (err != nil) != tt.wantErr {
				t.Fatalf("err = %v, wantErr %v", err, tt.wantErr)
			}
			if tt.wantErr {
				return
			}
			if got.CPUWeight != tt.wantWeight || got.CPUQuotaUs != tt.wantQuota || got.CPUBurstUs != tt.wantBurst {
				t.Errorf("knobs = %d/%d/%d, want %d/%d/%d",
					got.CPUWeight, got.CPUQuotaUs, got.CPUBurstUs, tt.wantWeight, tt.wantQuota, tt.wantBurst)
			}
			if got.NoWatchdog != tt.wantNoWatchdog {
				t.Errorf("NoWatchdog = %v, want %v", got.NoWatchdog, tt.wantNoWatchdog)
			}
			if !got.PCI || !got.NoBalloon {
				t.Errorf("PCI/NoBalloon not inherited from the snapshot: %v/%v", got.PCI, got.NoBalloon)
			}
		})
	}
}

func TestCloneVMConfigKeepsOrReplacesTheSnapshotsValues(t *testing.T) {
	snapCfg := types.SnapshotConfig{CPU: 2, Memory: 1 << 30, Storage: 10 << 30, QueueSize: 1024, DiskQueueSize: 256, Network: "snapnet", NoDirectIO: true}
	tests := []struct {
		name string
		req  CloneRequest
		want types.VMConfig
	}{
		{name: "kept", req: CloneRequest{Name: "c"}, want: types.VMConfig{Name: "c", QueueSize: 1024, DiskQueueSize: 256, Network: "snapnet", NoDirectIO: true}},
		{
			name: "replaced",
			req:  CloneRequest{Name: "c", QueueSize: 512, DiskQueueSize: 128, Network: "net", NoDirectIO: new(false)},
			want: types.VMConfig{Name: "c", QueueSize: 512, DiskQueueSize: 128, Network: "net"},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := cloneVMConfig(snapCfg, tt.req)
			if err != nil {
				t.Fatalf("cloneVMConfig: %v", err)
			}
			if got.Name != tt.want.Name || got.QueueSize != tt.want.QueueSize || got.DiskQueueSize != tt.want.DiskQueueSize || got.Network != tt.want.Network || got.NoDirectIO != tt.want.NoDirectIO {
				t.Errorf("config = %+v, want %+v", got, tt.want)
			}
		})
	}
}

func TestCloneVMConfigRefusesANetworkWithABridge(t *testing.T) {
	_, err := cloneVMConfig(types.SnapshotConfig{}, CloneRequest{Network: "net", Bridge: "br0"})
	if !errors.Is(err, utils.ErrInvalid) || err.Error() != "--network and --bridge are mutually exclusive" {
		t.Fatalf("cloneVMConfig = %v, want the --network/--bridge rejection", err)
	}
}

func TestEnsureFirmwarePath(t *testing.T) {
	tests := []struct {
		name         string
		arm64        bool
		firecracker  bool
		haveFirmware bool
		boot         types.BootConfig
		wantFirmware bool
		wantErr      bool
	}{
		{name: "arm64 oci gets the node firmware", arm64: true, haveFirmware: true, boot: types.BootConfig{KernelPath: "/boot/Image"}, wantFirmware: true},
		{name: "arm64 oci without firmware fails", arm64: true, boot: types.BootConfig{KernelPath: "/boot/Image"}, wantErr: true},
		{name: "arm64 firecracker oci stays kernel only", arm64: true, firecracker: true, boot: types.BootConfig{KernelPath: "/boot/Image"}},
		{name: "arm64 cloud image keeps its firmware", arm64: true, boot: types.BootConfig{FirmwarePath: "/fw/other.fd"}},
		{name: "x86 oci stays kernel only", haveFirmware: true, boot: types.BootConfig{KernelPath: "/boot/vmlinuz"}},
		{name: "x86 bootless config gets the node firmware", wantFirmware: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			orig := kernelViaFirmware
			kernelViaFirmware = tt.arm64
			t.Cleanup(func() { kernelViaFirmware = orig })

			conf := &config.Config{RootDir: t.TempDir()}
			typ := config.HypervisorCloudHypervisor
			if tt.firecracker {
				typ = config.HypervisorFirecracker
			}
			firmwarePath := images.FirmwarePath(conf.RootDir)
			if tt.haveFirmware {
				writeFile(t, firmwarePath, "fw")
			}
			boot := tt.boot
			err := ensureFirmwarePath(conf, &boot, typ)
			if tt.wantErr {
				if err == nil || !strings.Contains(err.Error(), firmwarePath) {
					t.Fatalf("err = %v, want one naming %s", err, firmwarePath)
				}
				if boot != tt.boot {
					t.Errorf("boot = %+v, want it untouched on error", boot)
				}
				return
			}
			if err != nil {
				t.Fatalf("ensureFirmwarePath: %v", err)
			}
			want := tt.boot
			if tt.wantFirmware {
				want.FirmwarePath = firmwarePath
			}
			if boot != want {
				t.Errorf("boot = %+v, want %+v", boot, want)
			}
		})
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
				if !errors.Is(err, utils.ErrInvalid) || !strings.Contains(err.Error(), tt.wantErr) {
					t.Fatalf("err = %v, want ErrInvalid naming %s", err, tt.wantErr)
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

func TestSanitizeVMName(t *testing.T) {
	tests := []struct {
		input string
		want  string
	}{
		{"ubuntu:24.04", "cocoon-ubuntu-24.04"},
		{"ghcr.io/foo/ubuntu:24.04", "cocoon-foo-ubuntu-24.04"},
		{"localhost:5000/myimg:latest", "cocoon-myimg"},
		{"library/nginx:1.25", "cocoon-nginx-1.25"},

		{"ghcr.io/ns/img@sha256:e3b0c44298fc1c149afbf4c8996fb92427ae41e4649b934ca495991b7852b855", "cocoon-ns-img"},
		{"ubuntu@sha256:e3b0c44298fc1c149afbf4c8996fb92427ae41e4649b934ca495991b7852b855", "cocoon-ubuntu"},

		{"ghcr.io/org/repo", "cocoon-org-repo"},
		{"alpine", "cocoon-alpine"},
	}
	for _, tt := range tests {
		t.Run(tt.input, func(t *testing.T) {
			got := sanitizeVMName(tt.input)
			if got != tt.want {
				t.Errorf("sanitizeVMName(%q) = %q, want %q", tt.input, got, tt.want)
			}
		})
	}
}

func TestSanitizeVMNameTruncation(t *testing.T) {
	long := "ghcr.io/" + strings.Repeat("a", 80) + ":latest"
	if got, want := sanitizeVMName(long), "cocoon-"+strings.Repeat("a", 56); got != want {
		t.Errorf("sanitizeVMName = %q, want %q", got, want)
	}
}

func TestNormalizeDataDiskSpecs(t *testing.T) {
	t.Run("auto names skip explicitly used", func(t *testing.T) {
		specs := []types.DataDiskSpec{
			{Size: 1 << 30},
			{Size: 1 << 30, Name: "data1"},
			{Size: 1 << 30},
		}
		if err := normalizeDataDiskSpecs(specs); err != nil {
			t.Fatal(err)
		}

		if specs[0].Name != "data2" {
			t.Errorf("specs[0].Name = %q, want data2", specs[0].Name)
		}
		if specs[2].Name != "data3" {
			t.Errorf("specs[2].Name = %q, want data3", specs[2].Name)
		}
	})

	t.Run("default fstype ext4 default mount /mnt/<name>", func(t *testing.T) {
		specs := []types.DataDiskSpec{{Size: 1 << 30, Name: "x"}}
		if err := normalizeDataDiskSpecs(specs); err != nil {
			t.Fatal(err)
		}
		if specs[0].FSType != "ext4" || specs[0].ResolvedMountPoint() != "/mnt/x" {
			t.Errorf("got %+v", specs[0])
		}
	})

	t.Run("fstype none requires empty mount", func(t *testing.T) {
		specs := []types.DataDiskSpec{
			{Size: 1 << 30, Name: "x", FSType: "none", MountPoint: new("/mnt/x")},
		}
		if err := normalizeDataDiskSpecs(specs); !errors.Is(err, utils.ErrInvalid) {
			t.Errorf("err = %v, want ErrInvalid for fstype=none with mount set", err)
		}
	})

	t.Run("a spec that did not come through the flag parser is checked", func(t *testing.T) {
		for want, spec := range map[string]types.DataDiskSpec{
			`--data-disk: invalid name "x/../../other/data-db"`:   {Size: 1 << 30, Name: "x/../../other/data-db"},
			"--data-disk: size 0 below the 16777216-byte minimum": {Name: "x"},
			`--data-disk: unsupported fstype "xfs"`:               {Size: 1 << 30, Name: "x", FSType: "xfs"},
			`--data-disk x: invalid mount "data"`:                 {Size: 1 << 30, Name: "x", MountPoint: new("data")},
			`--data-disk x: invalid mount "/a\nb"`:                {Size: 1 << 30, Name: "x", MountPoint: new("/a\nb")},
		} {
			if err := normalizeDataDiskSpecs([]types.DataDiskSpec{spec}); !errors.Is(err, utils.ErrInvalid) || err.Error() != want {
				t.Errorf("err = %v, want ErrInvalid with %q", err, want)
			}
		}
	})

	t.Run("explicit empty mount kept", func(t *testing.T) {
		specs := []types.DataDiskSpec{
			{Size: 1 << 30, Name: "x", MountPoint: new("")},
		}
		if err := normalizeDataDiskSpecs(specs); err != nil {
			t.Fatal(err)
		}
		if specs[0].ResolvedMountPoint() != "" {
			t.Errorf("expected empty mount preserved, got %q", specs[0].ResolvedMountPoint())
		}
	})

	t.Run("duplicate names rejected", func(t *testing.T) {
		specs := []types.DataDiskSpec{
			{Size: 1 << 30, Name: "dup"},
			{Size: 1 << 30, Name: "dup"},
		}
		if err := normalizeDataDiskSpecs(specs); err == nil {
			t.Error("expected duplicate-name error")
		}
	})
}
