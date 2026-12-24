package cloudhypervisor

import (
	"encoding/binary"
	"encoding/json/v2"
	"maps"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/cocoonstack/cocoon/config"
	"github.com/cocoonstack/cocoon/hypervisor"
	"github.com/cocoonstack/cocoon/types"
	"github.com/cocoonstack/cocoon/utils"
)

func TestRetargetCloneStorageOCI(t *testing.T) {
	configs := []*types.StorageConfig{
		{Path: "/old/layer.erofs", RO: true, Serial: "layer0", Role: types.StorageRoleLayer},
		{Path: "/old/cow.raw", RO: false, Serial: hypervisor.CowSerial, Role: types.StorageRoleCOW},
	}
	if _, err := retargetCloneStorage(configs, "/new/cow.raw", "/new", "", true); err != nil {
		t.Fatal(err)
	}
	if configs[0].Path != "/old/layer.erofs" {
		t.Errorf("RO layer path changed: %s", configs[0].Path)
	}
	if configs[1].Path != "/new/cow.raw" {
		t.Errorf("COW path not updated: %s", configs[1].Path)
	}
}

func TestRetargetCloneStorageNoCOW(t *testing.T) {
	configs := []*types.StorageConfig{
		{Path: "/old/layer.erofs", RO: true, Serial: "layer0", Role: types.StorageRoleLayer},
		{Path: "/old/data.raw", RO: false, Serial: "data1", Role: types.StorageRoleData},
	}
	_, err := retargetCloneStorage(configs, "/new/cow.raw", "/new", "", true)
	if err == nil {
		t.Fatal("expected error when no COW role disk")
	}
}

func TestCloneBlobIDsDirectBoot(t *testing.T) {
	configs := []*types.StorageConfig{
		{Path: "/blobs/layer0.erofs", Role: types.StorageRoleLayer},
		{Path: "/blobs/layer1.erofs", Role: types.StorageRoleLayer},
		{Path: "/run/vm/cow.raw", Role: types.StorageRoleCOW},
	}
	boot := &types.BootConfig{KernelPath: "/boot/layer1/vmlinuz", InitrdPath: "/boot/layer0/initrd.img"}
	got, err := cloneBlobIDs(configs, boot, "/run/vm/cow.raw")
	if err != nil {
		t.Fatalf("cloneBlobIDs: %v", err)
	}
	want := map[string]struct{}{"layer0": {}, "layer1": {}}
	if !maps.Equal(got, want) {
		t.Fatalf("blob IDs = %v, want %v", got, want)
	}
}

func TestCloneBlobIDsCloudimgPinsTheBackingBlob(t *testing.T) {
	overlay := filepath.Join(t.TempDir(), "overlay.qcow2")
	writeQcow2(t, overlay, "/blobs/basehex.qcow2")
	configs := []*types.StorageConfig{{Path: overlay, Role: types.StorageRoleCOW}}
	boot := &types.BootConfig{FirmwarePath: "/firmware/CLOUDHV.fd"}
	got, err := cloneBlobIDs(configs, boot, overlay)
	if err != nil {
		t.Fatalf("cloneBlobIDs: %v", err)
	}
	want := map[string]struct{}{"basehex": {}}
	if !maps.Equal(got, want) {
		t.Fatalf("blob IDs = %v, want the backing blob %v and not the overlay", got, want)
	}
}

func TestCloneBlobIDsCloudimgWithoutBackingKeepsTheReservation(t *testing.T) {
	overlay := filepath.Join(t.TempDir(), "overlay.qcow2")
	writeQcow2(t, overlay, "")
	got, err := cloneBlobIDs(nil, &types.BootConfig{FirmwarePath: "/firmware/CLOUDHV.fd"}, overlay)
	if err != nil {
		t.Fatalf("cloneBlobIDs: %v", err)
	}
	if got != nil {
		t.Fatalf("blob IDs = %v, want nil so FinalizeClone keeps the reserved set", got)
	}
}

func TestRestoreAndResumeCloneKeepsAWindowsGuestOnTheSnapshotClock(t *testing.T) {
	tests := []struct {
		name       string
		windows    bool
		keepPaused bool
		want       any
	}{
		{name: "a linux clone advances"},
		{name: "a windows clone preserves", windows: true, want: "Preserve"},
		{name: "a windows migration receive advances", windows: true, keepPaused: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var (
				mu   sync.Mutex
				body map[string]any
			)
			sock := serveCHHandler(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if filepath.Base(r.URL.Path) == "vm.restore" {
					mu.Lock()
					_ = json.UnmarshalRead(r.Body, &body)
					mu.Unlock()
				}
				w.WriteHeader(http.StatusNoContent)
			}))
			restoreTestClone(t, sock, &cloneResumeOpts{
				vmID:        "T",
				vmCfg:       &types.VMConfig{CPU: 2, Windows: tt.windows},
				directBoot:  true,
				snapshotCfg: &chVMConfig{},
				keepPaused:  tt.keepPaused,
			})
			mu.Lock()
			defer mu.Unlock()
			if got := body["clock_restore_mode"]; got != tt.want {
				t.Errorf("vm.restore clock_restore_mode = %v, want %v (body %v)", got, tt.want, body)
			}
		})
	}
}

func TestRestoreAndResumeCloneHotplugsByRoleWithQueueCPUs(t *testing.T) {
	var (
		mu    sync.Mutex
		added []chDisk
	)
	sock := serveCHHandler(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasSuffix(r.URL.Path, "vm.add-disk") {
			var d chDisk
			if err := json.UnmarshalRead(r.Body, &d); err != nil {
				w.WriteHeader(http.StatusBadRequest)
				return
			}
			mu.Lock()
			added = append(added, d)
			mu.Unlock()
		}
		w.WriteHeader(http.StatusNoContent)
	}))

	storageConfigs := []*types.StorageConfig{
		{Path: "/store/cow.raw", Role: types.StorageRoleCOW, Serial: "cocoon-cow"},
		{Path: "/run/cidata.img", RO: true, Role: types.StorageRoleCidata},
		{Path: "/run/extra.raw", Role: types.StorageRoleData, Serial: "extra"},
	}
	restoreTestClone(t, sock, &cloneResumeOpts{
		vmID:           "T",
		vmCfg:          &types.VMConfig{CPU: 2},
		storageConfigs: storageConfigs,
		dataDisks:      storageConfigs[2:],
		snapshotCfg:    &chVMConfig{},
		queueCPUs:      []int{8, 9},
	})

	mu.Lock()
	defer mu.Unlock()
	wantPaths := []string{"/run/cidata.img", "/run/extra.raw"}
	gotPaths := make([]string, len(added))
	for i, d := range added {
		gotPaths[i] = d.Path
	}
	if !slices.Equal(gotPaths, wantPaths) {
		t.Fatalf("vm.add-disk paths = %v, want %v", gotPaths, wantPaths)
	}
	if got := added[0].QueueAffinity; got != nil {
		t.Errorf("read-only cidata: got %+v, want none", got)
	}
	wantAffinity := []chQueueAffinity{{QueueIndex: 0, HostCPUs: []int{8}}, {QueueIndex: 1, HostCPUs: []int{9}}}
	if got := added[1].QueueAffinity; !slices.EqualFunc(got, wantAffinity, sameQueueAffinity) {
		t.Errorf("data disk: got %+v, want %+v", got, wantAffinity)
	}
}

func sameQueueAffinity(a, b chQueueAffinity) bool {
	return a.QueueIndex == b.QueueIndex && slices.Equal(a.HostCPUs, b.HostCPUs)
}

type tmpScopeConf struct {
	*Config
	parent string
}

func (c tmpScopeConf) CgroupParentDir() string { return c.parent }

func restoreTestClone(t *testing.T, sock string, opts *cloneResumeOpts) {
	t.Helper()
	scopeParent := t.TempDir()
	if err := os.Mkdir(filepath.Join(scopeParent, "vm-T.scope"), 0o755); err != nil {
		t.Fatalf("setup: %v", err)
	}
	ch := &CloudHypervisor{
		Backend: &hypervisor.Backend{Conf: tmpScopeConf{Config: NewConfig(&config.Config{}), parent: scopeParent}},
		conf:    NewConfig(&config.Config{}),
	}
	if err := ch.restoreAndResumeClone(t.Context(), 0, sock, t.TempDir(), opts); err != nil {
		t.Fatalf("restoreAndResumeClone: %v", err)
	}
}

func writeQcow2(t *testing.T, path, backing string) {
	t.Helper()
	hdr := make([]byte, 64)
	copy(hdr, utils.Qcow2Magic)
	binary.BigEndian.PutUint32(hdr[4:8], 3)
	if backing != "" {
		binary.BigEndian.PutUint64(hdr[8:16], uint64(len(hdr)))
		binary.BigEndian.PutUint32(hdr[16:20], uint32(len(backing)))
	}
	if err := os.WriteFile(path, append(hdr, backing...), 0o600); err != nil {
		t.Fatalf("write %s: %v", path, err)
	}
}
