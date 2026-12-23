package cloudhypervisor

import (
	"encoding/json/v2"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/cocoonstack/cocoon/types"
)

func TestPatchCHConfigPreservesUnknownFields(t *testing.T) {
	result := patchAndRead(t, baseCHConfig(), basePatchOpts())

	platform, ok := result["platform"].(map[string]any)
	if !ok {
		t.Fatal("platform section lost")
	}
	if platform["uuid"] != "12345678-1234-1234-1234-123456789abc" {
		t.Errorf("platform.uuid lost: got %v", platform["uuid"])
	}

	cpus := result["cpus"].(map[string]any)
	if _, ok := cpus["max_phys_bits"]; !ok {
		t.Error("cpus.max_phys_bits lost")
	}

	mem := result["memory"].(map[string]any)
	if _, ok := mem["hotplug_method"]; !ok {
		t.Error("memory.hotplug_method lost")
	}
	if _, ok := mem["thp"]; !ok {
		t.Error("memory.thp lost")
	}

	disks := result["disks"].([]any)
	for i, d := range disks {
		disk := d.(map[string]any)
		if _, ok := disk["pci_segment"]; !ok {
			t.Errorf("disk[%d].pci_segment lost", i)
		}
		if _, ok := disk["disable_io_uring"]; !ok {
			t.Errorf("disk[%d].disable_io_uring lost", i)
		}
		if _, ok := disk["id"]; !ok {
			t.Errorf("disk[%d].id lost", i)
		}
	}

	nets := result["net"].([]any)
	net0 := nets[0].(map[string]any)
	if net0["id"] != "_net0" {
		t.Errorf("net[0].id lost: got %v", net0["id"])
	}
	if _, ok := net0["pci_segment"]; !ok {
		t.Error("net[0].pci_segment lost")
	}
}

func TestPatchCHConfigUpdatesDiskPaths(t *testing.T) {
	result := patchAndRead(t, baseCHConfig(), basePatchOpts())
	disks := result["disks"].([]any)

	disk0 := disks[0].(map[string]any)
	if disk0["path"] != "/new/layer.erofs" {
		t.Errorf("disk[0].path: got %v, want /new/layer.erofs", disk0["path"])
	}

	disk1 := disks[1].(map[string]any)
	if disk1["path"] != "/new/cow.raw" {
		t.Errorf("disk[1].path: got %v, want /new/cow.raw", disk1["path"])
	}

	if disk0["id"] != "_disk0" {
		t.Errorf("disk[0].id changed: got %v", disk0["id"])
	}
}

func TestPatchCHConfigSerialConsole(t *testing.T) {
	t.Run("direct_boot", func(t *testing.T) {
		result := patchAndRead(t, baseCHConfig(), basePatchOpts())
		serial := result["serial"].(map[string]any)
		if serial["mode"] != "Off" {
			t.Errorf("serial.mode: got %v, want Off", serial["mode"])
		}
		console := result["console"].(map[string]any)
		if console["mode"] != "Pty" {
			t.Errorf("console.mode: got %v, want Pty", console["mode"])
		}
	})

	t.Run("uefi_boot", func(t *testing.T) {
		cfg := baseCHConfig()
		cfg["payload"] = map[string]any{"firmware": "/boot/OVMF.fd"}

		opts := basePatchOpts()
		opts.directBoot = false
		result := patchAndRead(t, cfg, opts)
		serial := result["serial"].(map[string]any)
		if serial["mode"] != "Socket" {
			t.Errorf("serial.mode: got %v, want Socket", serial["mode"])
		}
		if serial["socket"] != "/new/console.sock" {
			t.Errorf("serial.socket: got %v", serial["socket"])
		}
		console := result["console"].(map[string]any)
		if console["mode"] != "Off" {
			t.Errorf("console.mode: got %v, want Off", console["mode"])
		}
	})
}

func TestPatchCHConfigDiskCountMismatch(t *testing.T) {
	path := writeCHConfig(t, baseCHConfig())

	opts := basePatchOpts()

	opts.storageConfigs = append(opts.storageConfigs, &types.StorageConfig{Path: "/extra"})
	err := patchCHConfig(path, opts)
	if err == nil {
		t.Fatal("expected error for disk count mismatch")
	}
	if !strings.Contains(err.Error(), "array length mismatch") {
		t.Errorf("unexpected error: %v", err)
	}
}

func TestPatchCHConfigRetargetsNetTAPs(t *testing.T) {
	cfg := baseCHConfig()
	cfg["net"] = []any{
		map[string]any{"id": "_net2", "tap": "btSOURCE00-0", "mac": "96:39:e0:7e:03:6d", "num_queues": 2},
		map[string]any{"id": "_net3", "tap": "btSOURCE00-1", "mac": "96:39:e0:7e:03:6e", "num_queues": 2},
	}

	opts := basePatchOpts()
	opts.netTAPs = []string{"btCLONE000-0", "rmCLONE000-1"}
	result := patchAndRead(t, cfg, opts)
	nets := result["net"].([]any)
	for i, want := range opts.netTAPs {
		n := nets[i].(map[string]any)
		if n["tap"] != want {
			t.Errorf("net[%d].tap: got %v, want %v", i, n["tap"], want)
		}
	}
	n0 := nets[0].(map[string]any)
	if n0["id"] != "_net2" {
		t.Errorf("net[0].id changed: got %v", n0["id"])
	}
	if n0["mac"] != "96:39:e0:7e:03:6d" {
		t.Errorf("net[0].mac changed: got %v", n0["mac"])
	}
}

func TestPatchCHConfigQueueAffinity(t *testing.T) {
	tests := []struct {
		name      string
		queueCPUs []int
		want      []chQueueAffinity
	}{
		{name: "no pins drop the source host's mapping", queueCPUs: nil},
		{name: "pins re-derive the mapping", queueCPUs: []int{8, 9}, want: []chQueueAffinity{
			{QueueIndex: 0, HostCPUs: []int{8}},
			{QueueIndex: 1, HostCPUs: []int{9}},
		}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			cfg := baseCHConfig()
			sourceAffinity := []any{
				map[string]any{"queue_index": 0, "host_cpus": []any{0}},
				map[string]any{"queue_index": 1, "host_cpus": []any{1}},
			}
			cfg["disks"].([]any)[0].(map[string]any)["queue_affinity"] = sourceAffinity
			cfg["disks"].([]any)[1].(map[string]any)["queue_affinity"] = sourceAffinity
			path := writeCHConfig(t, cfg)

			opts := basePatchOpts()
			opts.cpu = 2
			opts.queueCPUs = tt.queueCPUs
			if err := patchCHConfig(path, opts); err != nil {
				t.Fatalf("patchCHConfig: %v", err)
			}

			patched, err := parseCHConfig(path)
			if err != nil {
				t.Fatalf("parseCHConfig: %v", err)
			}
			if got := patched.Disks[1].QueueAffinity; !slices.EqualFunc(got, tt.want, sameQueueAffinity) {
				t.Errorf("cow disk: got %+v, want %+v", got, tt.want)
			}
			if got := patched.Disks[0].QueueAffinity; got != nil {
				t.Errorf("read-only layer: got %+v, want none", got)
			}
		})
	}
}

func writeCHConfig(t *testing.T, cfg map[string]any) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "config.json")
	data, err := json.Marshal(cfg)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, data, 0o644); err != nil {
		t.Fatal(err)
	}
	return path
}

func patchAndRead(t *testing.T, cfg map[string]any, opts *patchOptions) map[string]any {
	t.Helper()
	path := writeCHConfig(t, cfg)
	if err := patchCHConfig(path, opts); err != nil {
		t.Fatalf("patchCHConfig: %v", err)
	}
	return readRawJSON(t, path)
}

func readRawJSON(t *testing.T, path string) map[string]any {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var result map[string]any
	if err := json.Unmarshal(data, &result); err != nil {
		t.Fatal(err)
	}
	return result
}

func baseCHConfig() map[string]any {
	return map[string]any{
		"payload": map[string]any{
			"kernel":    "/boot/vmlinux",
			"initramfs": "/boot/initrd",
			"cmdline":   "console=hvc0 old-cmdline",
		},
		"cpus": map[string]any{
			"boot_vcpus":    2,
			"max_vcpus":     8,
			"topology":      nil,
			"max_phys_bits": 46,
		},
		"memory": map[string]any{
			"size":           int64(1 << 30),
			"hugepages":      false,
			"hotplug_method": "Acpi",
			"shared":         false,
			"thp":            true,
		},
		"disks": []any{
			map[string]any{
				"id":               "_disk0",
				"path":             "/old/layer.erofs",
				"readonly":         true,
				"serial":           "layer0",
				"pci_segment":      0,
				"disable_io_uring": false,
			},
			map[string]any{
				"id":               "_disk1",
				"path":             "/old/cow.raw",
				"readonly":         false,
				"serial":           "cocoon-cow",
				"pci_segment":      0,
				"disable_io_uring": false,
				"sparse":           true,
			},
		},
		"net": []any{
			map[string]any{
				"id":          "_net0",
				"tap":         "old-tap0",
				"mac":         "aa:bb:cc:dd:ee:f0",
				"num_queues":  4,
				"queue_size":  256,
				"ip":          nil,
				"mask":        nil,
				"pci_segment": 0,
			},
		},
		"balloon": map[string]any{
			"id":                  "_balloon0",
			"size":                int64(1<<30) / 4,
			"deflate_on_oom":      true,
			"free_page_reporting": true,
		},
		"serial": map[string]any{
			"mode":   "Socket",
			"socket": "/old/console.sock",
		},
		"console": map[string]any{
			"mode": "Off",
		},
		"rng": map[string]any{
			"src": "/dev/urandom",
		},
		"watchdog": true,
		"platform": map[string]any{
			"num_pci_segments": 1,
			"uuid":             "12345678-1234-1234-1234-123456789abc",
			"serial_number":    nil,
			"oem_strings":      nil,
		},
	}
}

func basePatchOpts() *patchOptions {
	return &patchOptions{
		storageConfigs: []*types.StorageConfig{
			{Path: "/new/layer.erofs", RO: true, Serial: "layer0"},
			{Path: "/new/cow.raw", RO: false, Serial: "cocoon-cow"},
		},
		consoleSock: "/new/console.sock",
		directBoot:  true,
	}
}
