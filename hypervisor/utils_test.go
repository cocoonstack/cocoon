package hypervisor

import (
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"

	"github.com/cocoonstack/cocoon/types"
	"github.com/cocoonstack/cocoon/utils"
)

func TestHostCPUCountIgnoresAffinityMask(t *testing.T) {
	dir := t.TempDir()
	online := filepath.Join(dir, "online")
	if err := os.WriteFile(online, []byte("0-1023\n"), 0o600); err != nil {
		t.Fatalf("setup: %v", err)
	}
	if got := hostCPUCountAt(online); got != 1024 {
		t.Errorf("hostCPUCountAt(online) = %d, want the 1024 online cpus", got)
	}
	if got := hostCPUCountAt(filepath.Join(dir, "absent")); got != runtime.NumCPU() {
		t.Errorf("hostCPUCountAt(absent) = %d, want the runtime.NumCPU() fallback %d", got, runtime.NumCPU())
	}
}

func TestStartInScopeStartsNothingWithoutTheScope(t *testing.T) {
	cmd := exec.Command("true")
	if err := StartInScope(cmd, t.TempDir(), "vm1"); !errors.Is(err, os.ErrNotExist) || cmd.Process != nil {
		t.Fatalf("StartInScope = %v, process %v; want ErrNotExist and no process", err, cmd.Process)
	}
}

func TestQueueCPUs(t *testing.T) {
	tests := []struct {
		name      string
		queueCPUs string
		want      []int
	}{
		{name: "recorded pins parse", queueCPUs: "2-3", want: []int{2, 3}},
		{name: "no record is no pin", queueCPUs: ""},
		{name: "malformed list is no pin", queueCPUs: "0-"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := QueueCPUs(&VMRecord{QueueCPUs: tt.queueCPUs}); !slices.Equal(got, tt.want) {
				t.Errorf("got %v, want %v", got, tt.want)
			}
		})
	}
}

func TestValidateSnapshotIntegrity(t *testing.T) {
	dir := t.TempDir()
	mustWrite := func(name string) {
		t.Helper()
		if err := os.WriteFile(filepath.Join(dir, name), []byte("x"), 0o600); err != nil {
			t.Fatalf("write %s: %v", name, err)
		}
	}
	mustWrite("cow.raw")
	mustWrite("cidata.img")
	mustWrite("data-mydata.raw")

	sidecar := []*types.StorageConfig{
		{Path: "/blob/abc.erofs", RO: true, Role: types.StorageRoleLayer, Serial: "layer0"},
		{Path: "/src/runDir/cow.raw", RO: false, Role: types.StorageRoleCOW, Serial: CowSerial},
		{Path: "/src/runDir/data-mydata.raw", RO: false, Role: types.StorageRoleData, Serial: "mydata", FSType: "ext4"},
		{Path: "/src/runDir/cidata.img", RO: true, Role: types.StorageRoleCidata, Serial: ""},
	}

	t.Run("ok", func(t *testing.T) {
		if err := ValidateSnapshotIntegrity(dir, sidecar); err != nil {
			t.Errorf("expected ok, got %v", err)
		}
	})

	t.Run("missing data disk", func(t *testing.T) {
		bogus := slices.Clone(sidecar)
		bogus = append(bogus, &types.StorageConfig{
			Path: "/src/runDir/data-missing.raw", RO: false, Role: types.StorageRoleData,
			Serial: "missing", FSType: "ext4",
		})
		if err := ValidateSnapshotIntegrity(dir, bogus); err == nil {
			t.Error("expected error for missing data disk")
		}
	})

	t.Run("missing cow", func(t *testing.T) {
		empty := t.TempDir()
		if err := ValidateSnapshotIntegrity(empty, sidecar[:2]); err == nil {
			t.Error("expected error for missing cow.raw")
		}
	})

	t.Run("invalid sidecar rejected by ValidateStorageConfigs", func(t *testing.T) {
		bad := []*types.StorageConfig{
			{Path: "/x", RO: false, Role: types.StorageRoleLayer, Serial: "x"},
		}
		err := ValidateSnapshotIntegrity(dir, bad)
		if err == nil || !strings.Contains(err.Error(), "RO=true") {
			t.Errorf("expected structural error, got %v", err)
		}
	})

	t.Run("layers skipped (not in srcDir)", func(t *testing.T) {
		layerOnly := []*types.StorageConfig{
			{Path: "/some/other/blob.erofs", RO: true, Role: types.StorageRoleLayer, Serial: "l"},
		}
		if err := ValidateSnapshotIntegrity(dir, layerOnly); err != nil {
			t.Errorf("layer entries must not require srcDir presence: %v", err)
		}
	})
}

func TestValidateRoleSequence(t *testing.T) {
	tests := []struct {
		name    string
		sidecar []*types.StorageConfig
		rec     []*types.StorageConfig
		wantErr string
	}{
		{
			name: "exact match",
			sidecar: []*types.StorageConfig{
				{Role: types.StorageRoleLayer},
				{Role: types.StorageRoleCOW},
				{Role: types.StorageRoleData},
			},
			rec: []*types.StorageConfig{
				{Role: types.StorageRoleLayer},
				{Role: types.StorageRoleCOW},
				{Role: types.StorageRoleData},
			},
		},
		{
			name: "rec has trailing cidata not in sidecar",
			sidecar: []*types.StorageConfig{
				{Role: types.StorageRoleCOW},
				{Role: types.StorageRoleData},
			},
			rec: []*types.StorageConfig{
				{Role: types.StorageRoleCOW},
				{Role: types.StorageRoleData},
				{Role: types.StorageRoleCidata},
			},
		},
		{
			name: "sidecar longer than rec",
			sidecar: []*types.StorageConfig{
				{Role: types.StorageRoleCOW},
				{Role: types.StorageRoleData},
			},
			rec:     []*types.StorageConfig{{Role: types.StorageRoleCOW}},
			wantErr: "snapshot has",
		},
		{
			name: "role mismatch at index",
			sidecar: []*types.StorageConfig{
				{Role: types.StorageRoleCOW},
			},
			rec: []*types.StorageConfig{
				{Role: types.StorageRoleData},
			},
			wantErr: "role mismatch",
		},
		{
			name: "serial mismatch at index (tampered sidecar)",
			sidecar: []*types.StorageConfig{
				{Role: types.StorageRoleData, Serial: "evil"},
			},
			rec: []*types.StorageConfig{
				{Role: types.StorageRoleData, Serial: "data1"},
			},
			wantErr: "serial mismatch",
		},
		{
			name:    "rec extension is not cidata",
			sidecar: []*types.StorageConfig{{Role: types.StorageRoleCOW}},
			rec: []*types.StorageConfig{
				{Role: types.StorageRoleCOW},
				{Role: types.StorageRoleData},
			},
			wantErr: "must be cidata",
		},
		{
			name: "clone data disk recorded after cidata, snapshot taken after a cold start",
			sidecar: []*types.StorageConfig{
				{Role: types.StorageRoleCOW},
				{Role: types.StorageRoleData, Serial: "d"},
			},
			rec: []*types.StorageConfig{
				{Role: types.StorageRoleCOW},
				{Role: types.StorageRoleCidata},
				{Role: types.StorageRoleData, Serial: "d"},
			},
		},
		{
			name: "clone data disk recorded after cidata, snapshot taken before a restart",
			sidecar: []*types.StorageConfig{
				{Role: types.StorageRoleCOW},
				{Role: types.StorageRoleCidata},
				{Role: types.StorageRoleData, Serial: "d"},
			},
			rec: []*types.StorageConfig{
				{Role: types.StorageRoleCOW},
				{Role: types.StorageRoleCidata},
				{Role: types.StorageRoleData, Serial: "d"},
			},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			err := validateRoleSequence(tt.sidecar, tt.rec)
			if tt.wantErr == "" {
				if err != nil {
					t.Errorf("unexpected error: %v", err)
				}
				return
			}
			if err == nil {
				t.Fatal("expected error")
			}
			if !strings.Contains(err.Error(), tt.wantErr) {
				t.Errorf("error %q does not contain %q", err.Error(), tt.wantErr)
			}
		})
	}
}

func TestValidateResidentPaths(t *testing.T) {
	tests := []struct {
		name    string
		sidecar []*types.StorageConfig
		rec     []*types.StorageConfig
		wantErr string
	}{
		{
			name: "same VM",
			sidecar: []*types.StorageConfig{
				{Role: types.StorageRoleLayer, Path: "/root/blobs/l0"},
				{Role: types.StorageRoleCOW, Path: "/run/vm-a/cow.raw"},
				{Role: types.StorageRoleData, Serial: "x", Path: "/run/vm-a/data-x.raw"},
			},
			rec: []*types.StorageConfig{
				{Role: types.StorageRoleLayer, Path: "/root/blobs/l0"},
				{Role: types.StorageRoleCOW, Path: "/run/vm-a/cow.raw"},
				{Role: types.StorageRoleData, Serial: "x", Path: "/run/vm-a/data-x.raw"},
			},
		},
		{
			name: "another VM's COW",
			sidecar: []*types.StorageConfig{
				{Role: types.StorageRoleCOW, Path: "/run/vm-a/cow.raw"},
			},
			rec: []*types.StorageConfig{
				{Role: types.StorageRoleCOW, Path: "/run/vm-b/cow.raw"},
			},
			wantErr: "disk[0] is recorded at /run/vm-a/cow.raw",
		},
		{
			name: "another VM's data disk",
			sidecar: []*types.StorageConfig{
				{Role: types.StorageRoleCOW, Path: "/run/vm-a/cow.raw"},
				{Role: types.StorageRoleData, Serial: "x", Path: "/run/vm-a/data-x.raw"},
			},
			rec: []*types.StorageConfig{
				{Role: types.StorageRoleCOW, Path: "/run/vm-a/cow.raw"},
				{Role: types.StorageRoleData, Serial: "x", Path: "/run/vm-b/data-x.raw"},
			},
			wantErr: "disk[1] is recorded at /run/vm-a/data-x.raw",
		},
		{
			name: "shared layer elsewhere is not resident",
			sidecar: []*types.StorageConfig{
				{Role: types.StorageRoleLayer, Path: "/root/blobs/l0"},
				{Role: types.StorageRoleCOW, Path: "/run/vm-a/cow.raw"},
			},
			rec: []*types.StorageConfig{
				{Role: types.StorageRoleLayer, Path: "/root/blobs/l1"},
				{Role: types.StorageRoleCOW, Path: "/run/vm-a/cow.raw"},
			},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			err := ValidateResidentPaths(tt.sidecar, tt.rec)
			if tt.wantErr == "" {
				if err != nil {
					t.Errorf("unexpected error: %v", err)
				}
				return
			}
			if !errors.Is(err, utils.ErrInvalid) || !strings.Contains(err.Error(), tt.wantErr) {
				t.Errorf("error %v is not ErrInvalid with %q", err, tt.wantErr)
			}
		})
	}
}

func TestPrepareCloneDataDisksRefusesAnInheritedName(t *testing.T) {
	b, _ := newMeteringTestBackend(t)
	cfg := &types.VMConfig{DataDisks: []types.DataDiskSpec{{Name: "data1", Size: 1 << 30}}}
	_, err := b.PrepareCloneDataDisks(t.Context(), "vm1", cfg, []*types.StorageConfig{{Serial: "data1"}})
	if !errors.Is(err, utils.ErrInvalid) || !strings.Contains(err.Error(), `"data1" collides with a disk inherited from the snapshot`) {
		t.Fatalf("err = %v, want ErrInvalid naming the collision", err)
	}
}

func TestDataDiskBaseName(t *testing.T) {
	if got := DataDiskBaseName("foo"); got != "data-foo.raw" {
		t.Errorf("got %q, want data-foo.raw", got)
	}
}

func TestIsDataDiskFile(t *testing.T) {
	tests := []struct {
		name string
		want bool
	}{
		{"data-foo.raw", true},
		{"data-.raw", true},
		{"data.raw", false},
		{"foo-data.raw", false},
		{"data-foo.img", false},
		{"cow.raw", false},
		{"", false},
	}
	for _, tt := range tests {
		if got := IsDataDiskFile(tt.name); got != tt.want {
			t.Errorf("IsDataDiskFile(%q) = %v, want %v", tt.name, got, tt.want)
		}
	}
}

func TestBuildBaseCmdline(t *testing.T) {
	const (
		chPrefix = "console=hvc0 loglevel=3"
		fcPrefix = "console=ttyS0 reboot=k loglevel=3 i8042.noaux 8250.nr_uarts=1"
	)
	nics := []*types.NetworkConfig{
		{Network: &types.Network{IP: "10.0.0.2", Gateway: "10.0.0.1", Prefix: 24}},
	}

	tests := []struct {
		name, prefix, layers, cow string
		nics                      []*types.NetworkConfig
		dns                       []string
		want                      string
	}{
		{
			name: "ch no network", prefix: chPrefix, layers: "L0,L1", cow: "cow",
			want: "console=hvc0 loglevel=3 boot=cocoon-overlay cocoon.layers=L0,L1 cocoon.cow=cow clocksource=kvm-clock rw",
		},
		{
			name: "fc no network", prefix: fcPrefix, layers: "/dev/vda", cow: "/dev/vdb",
			want: "console=ttyS0 reboot=k loglevel=3 i8042.noaux 8250.nr_uarts=1 boot=cocoon-overlay cocoon.layers=/dev/vda cocoon.cow=/dev/vdb clocksource=kvm-clock rw",
		},
		{
			name: "ch with nic + dns", prefix: chPrefix, layers: "L", cow: "C", nics: nics, dns: []string{"1.1.1.1"},
			want: "console=hvc0 loglevel=3 boot=cocoon-overlay cocoon.layers=L cocoon.cow=C clocksource=kvm-clock rw net.ifnames=0 cocoon.hostname=vm ip=10.0.0.2::10.0.0.1:255.255.255.0::eth0:off:1.1.1.1",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := BuildBaseCmdline(tt.prefix, tt.layers, tt.cow, tt.nics, "vm", tt.dns)
			if got != tt.want {
				t.Errorf("BuildBaseCmdline mismatch:\n got: %q\nwant: %q", got, tt.want)
			}
		})
	}
}

func TestBuildIPParams(t *testing.T) {
	nics := []*types.NetworkConfig{
		{Network: &types.Network{IP: "10.0.0.2", Gateway: "10.0.0.1", Prefix: 24}},
		{},
		{Network: &types.Network{IP: "10.1.0.2", Prefix: 16}},
	}
	const (
		eth0 = " ip=10.0.0.2::10.0.0.1:255.255.255.0::eth0:off"
		eth2 = " ip=10.1.0.2:::255.255.0.0::eth2:off"
	)
	for _, tt := range []struct {
		dns  []string
		want string
	}{
		{nil, " cocoon.hostname=vm" + eth0 + eth2},
		{[]string{"1.1.1.1"}, " cocoon.hostname=vm" + eth0 + ":1.1.1.1" + eth2 + ":1.1.1.1"},
		{[]string{"1.1.1.1", "8.8.8.8"}, " cocoon.hostname=vm" + eth0 + ":1.1.1.1:8.8.8.8" + eth2 + ":1.1.1.1:8.8.8.8"},
		{[]string{"1.1.1.1", "8.8.8.8", "9.9.9.9"}, " cocoon.hostname=vm" + eth0 + ":1.1.1.1:8.8.8.8" + eth2 + ":1.1.1.1:8.8.8.8"},
	} {
		if got := buildIPParams(nics, "vm", tt.dns); got != tt.want {
			t.Errorf("dns %v:\n got: %q\nwant: %q", tt.dns, got, tt.want)
		}
	}
}

func TestDiskPathByRole(t *testing.T) {
	configs := []*types.StorageConfig{
		{Path: "/r/layer.erofs", Role: types.StorageRoleLayer},
		{Path: "/r/cow.raw", Role: types.StorageRoleCOW},
		{Path: "/r/data-a.raw", Role: types.StorageRoleData},
	}
	if got := DiskPathByRole(configs, types.StorageRoleCOW); got != "/r/cow.raw" {
		t.Fatalf("cow path = %q", got)
	}
	if got := DiskPathByRole(configs, types.StorageRoleCidata); got != "" {
		t.Fatalf("missing role must return empty, got %q", got)
	}
}

func TestCleanupRuntimeFilesExpandsPatterns(t *testing.T) {
	runDir := t.TempDir()
	for _, name := range []string{"api.sock", "snapdisk-a.raw", "snapdisk-b.qcow2", "cow.raw"} {
		if err := os.WriteFile(filepath.Join(runDir, name), nil, 0o600); err != nil {
			t.Fatalf("setup: %v", err)
		}
	}
	if err := os.Symlink("/nonexistent/pts/9", filepath.Join(runDir, "console.pty")); err != nil {
		t.Fatalf("setup: %v", err)
	}

	CleanupRuntimeFiles(t.Context(), runDir, []string{"api.sock", "console.pty", "missing.pid", "snapdisk-*"})

	entries, err := os.ReadDir(runDir)
	if err != nil {
		t.Fatalf("read run dir: %v", err)
	}
	var left []string
	for _, e := range entries {
		left = append(left, e.Name())
	}
	if !slices.Equal(left, []string{"cow.raw"}) {
		t.Errorf("left in run dir = %v, want [cow.raw]", left)
	}
}

func TestBalloonSize(t *testing.T) {
	tests := []struct {
		name     string
		cfg      types.Config
		wantSize int64
		wantOK   bool
	}{
		{"quarter of memory", types.Config{Memory: 1 << 30}, 256 << 20, true},
		{"below the floor", types.Config{Memory: 128 << 20}, 0, false},
		{"windows", types.Config{Memory: 1 << 30, Windows: true}, 0, false},
		{"opted out", types.Config{Memory: 1 << 30, NoBalloon: true}, 0, false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			size, ok := BalloonSize(tt.cfg)
			if size != tt.wantSize || ok != tt.wantOK {
				t.Errorf("BalloonSize = (%d, %v), want (%d, %v)", size, ok, tt.wantSize, tt.wantOK)
			}
		})
	}
}

func TestReverseLayersOrder(t *testing.T) {
	configs := []*types.StorageConfig{
		{Role: types.StorageRoleLayer, Serial: "L0"},
		{Role: types.StorageRoleLayer, Serial: "L1"},
		{Role: types.StorageRoleCOW, Serial: "C"},
		{Role: types.StorageRoleLayer, Serial: "L2"},
	}
	got := ReverseLayers(configs, func(_ int, sc *types.StorageConfig) string { return sc.Serial })
	if want := []string{"L2", "L1", "L0"}; !slices.Equal(got, want) {
		t.Errorf("got %v, want %v", got, want)
	}
}

func TestReverseLayersIndexCallback(t *testing.T) {
	configs := []*types.StorageConfig{
		{Role: types.StorageRoleLayer},
		{Role: types.StorageRoleLayer},
		{Role: types.StorageRoleLayer},
	}
	got := ReverseLayers(configs, func(idx int, _ *types.StorageConfig) int { return idx })
	if want := []int{2, 1, 0}; !slices.Equal(got, want) {
		t.Errorf("got %v, want %v", got, want)
	}
}

func TestReverseLayersNoLayers(t *testing.T) {
	configs := []*types.StorageConfig{
		{Role: types.StorageRoleCOW},
	}
	got := ReverseLayers(configs, func(_ int, sc *types.StorageConfig) string { return sc.Serial })
	if len(got) != 0 {
		t.Errorf("got %d, want 0", len(got))
	}
}
