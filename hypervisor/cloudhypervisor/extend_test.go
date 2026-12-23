package cloudhypervisor

import (
	"encoding/json/jsontext"
	"errors"
	"fmt"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/cocoonstack/cocoon/config"
	"github.com/cocoonstack/cocoon/extend/balloon"
	"github.com/cocoonstack/cocoon/extend/disk"
	"github.com/cocoonstack/cocoon/extend/fs"
	"github.com/cocoonstack/cocoon/extend/netresize"
	"github.com/cocoonstack/cocoon/extend/vfio"
	"github.com/cocoonstack/cocoon/hypervisor"
	metasqlite "github.com/cocoonstack/cocoon/meta/sqlite"
	"github.com/cocoonstack/cocoon/meta/tombstone"
	"github.com/cocoonstack/cocoon/types"
	"github.com/cocoonstack/cocoon/utils"
)

func TestDiskAttached(t *testing.T) {
	id := disk.DeriveID("db")
	info := &chVMInfoResponse{DeviceTree: virtioNodes(id, disk.DeriveID("held"))}
	info.Config.Disks = []chDisk{
		{ID: "_disk0", Path: "/vm/cow.raw", Serial: "root"},
		{ID: id, Path: "/vols/db.raw", ReadOnly: true, Serial: "db"},
	}
	tests := []struct {
		name, diskName, path string
		readOnly             bool
		want, wantErr        string
	}{
		{"free", "cache", "/vols/cache.raw", false, "", ""},
		{"identical", "db", "/vols/db.raw", true, id, ""},
		{"same name other path", "db", "/vols/other.raw", true, "", "different path or mode"},
		{"same name other mode", "db", "/vols/db.raw", false, "", "different path or mode"},
		{"serial in use", "root", "/vols/root.raw", false, "", "serial"},
		{"detached but not ejected", "held", "/vols/held.raw", false, "", "has not ejected"},
		{"same path other name", "db2", "/vols/db.raw", true, "", "already attached as"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := findAttachedDisk(info, disk.DeriveID(tt.diskName), tt.diskName, tt.path, tt.readOnly)
			if got != tt.want {
				t.Errorf("existing id = %q, want %q", got, tt.want)
			}
			if tt.wantErr == "" && err != nil {
				t.Fatalf("unexpected error: %v", err)
			}
			if tt.wantErr != "" && (!errors.Is(err, hypervisor.ErrAttachConflict) || !strings.Contains(err.Error(), tt.wantErr)) {
				t.Fatalf("err = %v, want ErrAttachConflict containing %q", err, tt.wantErr)
			}
		})
	}
}

func TestFsAttachAndDetachRefusalsCarryTheirKind(t *testing.T) {
	ch, id := newRunningCHVM(t, `{"state":"Running","config":{"memory":{"size":1,"shared":true},"fs":[{"id":"`+fs.DeriveID("data")+`","tag":"data","socket":"/run/data.sock"}]},"device_tree":{"`+disk.DeriveID("db")+`":{},"_virtio-pci-`+fs.DeriveID("held")+`":{}}}`)
	ctx := t.Context()
	tests := []struct {
		name   string
		call   func() error
		wantIs error
		want   string
	}{
		{"an fs tag attached twice", func() error {
			_, err := ch.FsAttach(ctx, id, fs.Spec{Tag: "data", Socket: "/run/other.sock"})
			return err
		}, hypervisor.ErrAttachConflict, `fs tag "data" already attached`},
		{"an fs tag the guest has not ejected", func() error {
			_, err := ch.FsAttach(ctx, id, fs.Spec{Tag: "held", Socket: "/run/held.sock"})
			return err
		}, hypervisor.ErrAttachConflict, `the guest has not ejected "cocoon-fs-held"; detach it again first`},
		{"an fs tag never attached", func() error { return ch.FsDetach(ctx, id, "cache") }, hypervisor.ErrNotAttached, `fs tag "cache" not attached`},
		{"a device never attached", func() error { return ch.DeviceDetach(ctx, id, "gpu0") }, hypervisor.ErrNotAttached, `device id "gpu0" not attached`},
		{"a disk detached as a device", func() error { return ch.DeviceDetach(ctx, id, disk.DeriveID("db")) }, hypervisor.ErrNotAttached, `device id "cocoon-disk-db" not attached`},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if err := tt.call(); !errors.Is(err, tt.wantIs) || err.Error() != tt.want {
				t.Fatalf("err = %v, want errors.Is %v with %q", err, tt.wantIs, tt.want)
			}
		})
	}
}

func TestRefusalsOfTheRequestAreInvalid(t *testing.T) {
	ch, id := newRunningCHVM(t, `{"state":"Running","config":{"memory":{"size":1073741824,"shared":false},"balloon":{"size":0}}}`)
	ctx := t.Context()
	tests := []struct {
		name string
		call func() error
		want string
	}{
		{"fs attach to a VM without shared memory", func() error {
			_, err := ch.FsAttach(ctx, id, fs.Spec{Tag: "data", Socket: "/run/data.sock"})
			return err
		}, "fs attach requires the VM to be created with --shared-memory"},
		{"an fs spec without a socket", func() error {
			_, err := ch.FsAttach(ctx, id, fs.Spec{Tag: "data"})
			return err
		}, "socket is required"},
		{"a relative disk path", func() error {
			_, err := ch.DiskAttach(ctx, id, disk.Spec{Path: "data.raw", Name: "data1"})
			return err
		}, "path must be absolute"},
		{"a disk path that is not there", func() error {
			_, err := ch.DiskAttach(ctx, id, disk.Spec{Path: "/no/such/disk.raw", Name: "data1"})
			return err
		}, "disk path: "},
		{"a disk name out of the pattern on detach", func() error { return ch.DiskDetach(ctx, id, "Bad/Name") }, `name "Bad/Name" invalid`},
		{"a pci address that is no address", func() error {
			_, err := ch.DeviceAttach(ctx, id, vfio.Spec{PCI: "gpu"})
			return err
		}, "expect BDF"},
		{"a pci address without a device", func() error {
			_, err := ch.DeviceAttach(ctx, id, vfio.Spec{PCI: "ff:1f.7"})
			return err
		}, "pci path /sys/bus/pci/devices/0000:ff:1f.7: "},
		{"a negative NIC count", func() error {
			_, err := ch.NetResize(ctx, id, netresize.Spec{Target: -1}, nil)
			return err
		}, "--nics must be non-negative, got -1"},
		{"a balloon target of all the guest memory", func() error {
			_, err := ch.BalloonResize(ctx, id, balloon.Spec{Size: 1 << 30})
			return err
		}, "balloon size 1073741824 must be below guest memory 1073741824"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if err := tt.call(); !errors.Is(err, utils.ErrInvalid) || !strings.Contains(err.Error(), tt.want) {
				t.Fatalf("err = %v, want ErrInvalid with %q", err, tt.want)
			}
		})
	}
}

func TestRunningViewListsWhatTheVMMHolds(t *testing.T) {
	ch, id := newRunningCHVM(t, `{"state":"Running","memory_actual_size":536870912,"config":{
		"memory":{"size":1073741824},"balloon":{"size":536870912},
		"disks":[{"id":"_disk0","path":"/layer.erofs","readonly":true},{"id":"cocoon-disk-db","path":"/v/db.raw","serial":"db"}],
		"fs":[{"id":"cocoon-fs-src","tag":"src","socket":"/s.sock"}],
		"devices":[{"id":"gpu0","path":"/sys/bus/pci/devices/0000:01:00.0/"}]}}`)
	view, err := ch.RunningView(t.Context(), id)
	if err != nil {
		t.Fatalf("RunningView: %v", err)
	}
	if want := []disk.Attached{{ID: "cocoon-disk-db", Name: "db", Path: "/v/db.raw"}}; !slices.Equal(view.Disks, want) {
		t.Errorf("disks = %+v, want %+v", view.Disks, want)
	}
	if want := []fs.Attached{{ID: "cocoon-fs-src", Tag: "src", Socket: "/s.sock"}}; !slices.Equal(view.Fs, want) {
		t.Errorf("fs = %+v, want %+v", view.Fs, want)
	}
	if len(view.Devices) != 1 || view.Devices[0].ID != "gpu0" {
		t.Errorf("devices = %+v, want gpu0", view.Devices)
	}
	if view.Balloon == nil || view.Balloon.Target != 512<<20 {
		t.Errorf("balloon = %+v, want a 512 MiB target", view.Balloon)
	}
}

func TestCheckSnapshotImage(t *testing.T) {
	rec := &hypervisor.VMRecord{
		ID: "target-vm",
		StorageConfigs: []*types.StorageConfig{
			{Path: "/local/blobs/aaa.erofs", RO: true, Role: types.StorageRoleLayer},
			{Path: "/local/blobs/bbb.erofs", RO: true, Role: types.StorageRoleLayer},
			{Path: "/local/run/vm/cow.raw", Role: types.StorageRoleCOW},
		},
		ImageBlobIDs: map[string]struct{}{"aaa": {}, "bbb": {}, "kkk": {}},
	}
	tests := []struct {
		name    string
		layers  []string
		blobIDs map[string]struct{}
		wantErr bool
	}{
		{"same image on another root", []string{"/remote/blobs/aaa.erofs", "/remote/blobs/bbb.erofs"}, map[string]struct{}{"aaa": {}, "bbb": {}, "kkk": {}}, false},
		{"layers in another order", []string{"/remote/blobs/bbb.erofs", "/remote/blobs/aaa.erofs"}, map[string]struct{}{"aaa": {}, "bbb": {}, "kkk": {}}, true},
		{"another blob set", []string{"/remote/blobs/aaa.erofs", "/remote/blobs/bbb.erofs"}, map[string]struct{}{"aaa": {}, "bbb": {}, "zzz": {}}, true},
		{"another image", []string{"/remote/blobs/ccc.erofs"}, map[string]struct{}{"ccc": {}, "kkk": {}}, true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			sidecar := []*types.StorageConfig{{Path: "/remote/run/vm/cow.raw", Role: types.StorageRoleCOW}}
			for _, p := range tt.layers {
				sidecar = append(sidecar, &types.StorageConfig{Path: p, RO: true, Role: types.StorageRoleLayer})
			}
			err := checkSnapshotImage(sidecar, tt.blobIDs, rec)
			if errors.Is(err, utils.ErrInvalid) != tt.wantErr || (err != nil) != tt.wantErr {
				t.Fatalf("checkSnapshotImage = %v, want ErrInvalid: %v", err, tt.wantErr)
			}
			if err != nil && (!strings.Contains(err.Error(), "target-vm") || !strings.Contains(err.Error(), "[aaa bbb]") || !strings.Contains(err.Error(), "[aaa bbb kkk]")) {
				t.Errorf("error %q does not name both sides", err)
			}
		})
	}
}

func TestCheckSnapshotImageCloudimg(t *testing.T) {
	rec := &hypervisor.VMRecord{
		StorageConfigs: []*types.StorageConfig{{Path: "/local/run/vm/overlay.qcow2", Role: types.StorageRoleCOW}},
		ImageBlobIDs:   map[string]struct{}{"base": {}},
	}
	sidecar := []*types.StorageConfig{{Path: "/remote/run/vm/overlay.qcow2", Role: types.StorageRoleCOW}}
	if err := checkSnapshotImage(sidecar, map[string]struct{}{"base": {}}, rec); err != nil {
		t.Errorf("same base rejected: %v", err)
	}
	if err := checkSnapshotImage(sidecar, map[string]struct{}{"other": {}}, rec); err == nil {
		t.Error("another base accepted")
	}
}

func TestSnapshotDiskPathKeepsTheFormat(t *testing.T) {
	tests := []struct {
		cowFile, wantFormat, wantPath string
	}{
		{"cow.raw", formatRaw, "/run/vm/snapdisk-snap-ab.raw"},
		{"overlay.qcow2", formatQcow2, "/run/vm/snapdisk-snap-ab.qcow2"},
	}
	for _, tt := range tests {
		format := snapshotDiskFormat(tt.cowFile)
		if format != tt.wantFormat {
			t.Errorf("snapshotDiskFormat(%q) = %q, want %q", tt.cowFile, format, tt.wantFormat)
		}
		if got := snapshotDiskPath("/run/vm", "snap-ab", format); got != tt.wantPath {
			t.Errorf("snapshotDiskPath = %q, want %q", got, tt.wantPath)
		}
	}
}

func TestRemoveSnapshotDisks(t *testing.T) {
	runDir := t.TempDir()
	writeRunFiles(t, runDir, "snapdisk-a.raw", "snapdisk-a.qcow2", "snapdisk-b.raw", "cow.raw")

	if err := removeSnapshotDisks(runDir, "a"); err != nil {
		t.Fatalf("removeSnapshotDisks: %v", err)
	}
	if err := removeSnapshotDisks(runDir, "a"); err != nil {
		t.Fatalf("repeat removeSnapshotDisks: %v", err)
	}
	if got := runFiles(t, runDir); !slices.Equal(got, []string{"cow.raw", "snapdisk-b.raw"}) {
		t.Errorf("left in run dir = %v, want [cow.raw snapdisk-b.raw]", got)
	}
}

func TestRuntimeFilesSweepSnapshotDisks(t *testing.T) {
	runDir := t.TempDir()
	writeRunFiles(t, runDir, "snapdisk-a.raw", "snapdisk-b.qcow2", pidFileName, "cow.raw", "overlay.qcow2")

	hypervisor.CleanupRuntimeFiles(t.Context(), runDir, runtimeFiles)

	if got := runFiles(t, runDir); !slices.Equal(got, []string{"cow.raw", "overlay.qcow2"}) {
		t.Errorf("left in run dir = %v, want [cow.raw overlay.qcow2]", got)
	}
}

func newRunningCHVM(t *testing.T, vmInfo string) (*CloudHypervisor, string) {
	t.Helper()
	const id = "vm1"
	ctx := t.Context()
	root, err := os.MkdirTemp("/tmp", "cocoon-test-")
	if err != nil {
		t.Fatalf("temp dir: %v", err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(root) })

	dbPath := filepath.Join(root, metasqlite.DBFileName)
	ns := metasqlite.Namespace{Name: hypervisor.VMNamespaceName(typ), Tables: []string{hypervisor.TableRecords, hypervisor.TableNames, hypervisor.TablePlacements, tombstone.TableName}}
	if err = metasqlite.Init(ctx, dbPath, ns); err != nil {
		t.Fatalf("init store: %v", err)
	}
	store, err := metasqlite.Open(dbPath, ns)
	if err != nil {
		t.Fatalf("open store: %v", err)
	}
	t.Cleanup(func() { _ = store.Close() })
	ch, err := New(&config.Config{RootDir: root, RunDir: filepath.Join(root, "run"), LogDir: filepath.Join(root, "log"), CHBinary: "cloud-hypervisor"}, nil, store)
	if err != nil {
		t.Fatalf("New: %v", err)
	}

	runDir := ch.conf.VMRunDir(id)
	if err = os.MkdirAll(runDir, 0o700); err != nil {
		t.Fatalf("run dir: %v", err)
	}
	if err = ch.ReserveVM(ctx, id, &types.VMConfig{Name: "n1"}, nil, runDir, ch.conf.VMLogDir(id)); err != nil {
		t.Fatalf("ReserveVM: %v", err)
	}
	if err = ch.UpdateRecord(ctx, id, func(r *hypervisor.VMRecord) error { r.State = types.VMStateRunning; return nil }); err != nil {
		t.Fatalf("set running: %v", err)
	}

	sock := hypervisor.SocketPath(runDir)
	ln, err := net.Listen("unix", sock)
	if err != nil {
		t.Fatalf("listen: %v", err)
	}
	mux := http.NewServeMux()
	mux.HandleFunc("GET /api/v1/vm.info", func(w http.ResponseWriter, _ *http.Request) { _, _ = w.Write([]byte(vmInfo)) })
	srv := &http.Server{Handler: mux, ReadHeaderTimeout: time.Second}
	go func() { _ = srv.Serve(ln) }()
	t.Cleanup(func() { _ = srv.Close() })

	vmm := exec.Command("bash", "-c", fmt.Sprintf("exec -a %s tail -f /dev/null %q", ch.conf.BinaryName(), sock))
	if err = vmm.Start(); err != nil {
		t.Fatalf("start fake VMM: %v", err)
	}
	t.Cleanup(func() {
		_ = vmm.Process.Kill()
		_ = vmm.Wait()
	})
	if err = utils.WaitFor(ctx, 5*time.Second, time.Millisecond, func() (bool, error) {
		return utils.VerifyProcessCmdline(vmm.Process.Pid, sock), nil
	}); err != nil {
		t.Fatalf("fake VMM never execed: %v", err)
	}
	if err = os.WriteFile(ch.PIDFilePath(runDir), []byte(strconv.Itoa(vmm.Process.Pid)), 0o600); err != nil {
		t.Fatalf("write pidfile: %v", err)
	}
	return ch, id
}

func virtioNodes(ids ...string) map[string]jsontext.Value {
	tree := map[string]jsontext.Value{}
	for _, id := range ids {
		tree[id], tree["_virtio-pci-"+id] = jsontext.Value(`{}`), jsontext.Value(`{}`)
	}
	return tree
}

func writeRunFiles(t *testing.T, dir string, names ...string) {
	t.Helper()
	for _, name := range names {
		writeMigrateFile(t, dir, name, "")
	}
}

func runFiles(t *testing.T, dir string) []string {
	t.Helper()
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatalf("read %s: %v", dir, err)
	}
	var names []string
	for _, e := range entries {
		names = append(names, e.Name())
	}
	return names
}
