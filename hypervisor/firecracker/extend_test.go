package firecracker

import (
	"context"
	"encoding/json/v2"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/cocoonstack/cocoon/extend/balloon"
	"github.com/cocoonstack/cocoon/extend/disk"
	"github.com/cocoonstack/cocoon/hypervisor"
	"github.com/cocoonstack/cocoon/types"
	"github.com/cocoonstack/cocoon/utils"
)

func TestFCNICOpsRoundTrip(t *testing.T) {
	srv := newFCStub(t, fcVMConfig{NetworkInterfaces: []fcNetworkInterface{{IfaceID: "eth0", HostDevName: "tap-0", GuestMAC: "aa:bb:cc:dd:ee:00"}}})
	ops := fcNICOps{hc: srv.client}
	ctx := t.Context()

	id, err := ops.AddNIC(ctx, 1, &types.NetworkConfig{TAP: "tap-1", MAC: "aa:bb:cc:dd:ee:01", MTU: 9000})
	if err != nil || id != "eth1" {
		t.Fatalf("AddNIC = %q, %v; want eth1", id, err)
	}
	live, err := ops.LiveNICs(ctx)
	if err != nil {
		t.Fatalf("LiveNICs: %v", err)
	}
	if len(live) != 2 || live[1] != (hypervisor.LiveNIC{ID: "eth1", Index: 1}) {
		t.Fatalf("live = %+v, want the hot-plugged eth1 placed at slot 1", live)
	}
	if got := srv.put("/network-interfaces/eth1"); !strings.Contains(got, `"mtu":9000`) {
		t.Fatalf("PUT body %s, want the TAP MTU advertised", got)
	}
	if err := ops.RemoveNIC(ctx, "eth1"); err != nil {
		t.Fatalf("RemoveNIC: %v", err)
	}
	if !slices.Equal(srv.deleted(), []string{"/network-interfaces/eth1"}) {
		t.Fatalf("deleted = %v, want eth1 unplugged", srv.deleted())
	}
}

func TestRequirePCI(t *testing.T) {
	rec := &hypervisor.VMRecord{ID: "vm1"}
	if err := requirePCI(rec, disk.ErrUnsupportedBackend); err == nil || !strings.Contains(err.Error(), "MMIO") {
		t.Fatalf("err = %v, want an MMIO rejection wrapping the backend error", err)
	}
	rec.Config.PCI = true
	if err := requirePCI(rec, disk.ErrUnsupportedBackend); err != nil {
		t.Fatalf("a --pci VM must pass: %v", err)
	}
}

func TestDriveAttached(t *testing.T) {
	cfg := &fcVMConfig{Drives: []fcDrive{
		{DriveID: "drive_0", PathOnHost: "/layer.erofs"},
		{DriveID: hotDiskIDPrefix + "db", PathOnHost: "/vols/db.raw", IsReadOnly: true},
	}}
	tests := []struct {
		name, id, path string
		readOnly       bool
		want, wantErr  string
	}{
		{"free", hotDiskIDPrefix + "cache", "/vols/cache.raw", false, "", ""},
		{"identical", hotDiskIDPrefix + "db", "/vols/db.raw", true, hotDiskIDPrefix + "db", ""},
		{"same name other path", hotDiskIDPrefix + "db", "/vols/other.raw", true, "", "different path or mode"},
		{"same name other mode", hotDiskIDPrefix + "db", "/vols/db.raw", false, "", "different path or mode"},
		{"same path other name", hotDiskIDPrefix + "db2", "/vols/db.raw", true, "", "already attached as"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := driveAttached(cfg, tt.id, tt.path, tt.readOnly)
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

func TestHotDiskID(t *testing.T) {
	id, err := hotDiskID("scratch_1")
	if err != nil || id != "cocoon_disk_scratch_1" || hotDiskName(id) != "scratch_1" {
		t.Fatalf("hotDiskID = %q, %v; round trip %q", id, err, hotDiskName(id))
	}
	if _, err := hotDiskID("my-disk"); !errors.Is(err, utils.ErrInvalid) {
		t.Fatal("a hyphenated name must be rejected: Firecracker ids allow only [A-Za-z0-9_]")
	}
	if hotDiskName("drive_3") != "" || hotDiskName("cocoon_disk_") != "" {
		t.Fatal("create-path and malformed ids must not read as hot-attached disks")
	}
}

func TestDiskDetachRejectsAnInvalidNameBeforeLocking(t *testing.T) {
	for _, name := range []string{"", "Bad/Name", "my-disk"} {
		if err := (&Firecracker{}).DiskDetach(t.Context(), "vm1", name); !errors.Is(err, utils.ErrInvalid) {
			t.Errorf("DiskDetach(%q) = %v, want a name rejection", name, err)
		}
	}
}

func TestRefuseUnrecordedDevices(t *testing.T) {
	rec := &hypervisor.VMRecord{NetworkConfigs: []*types.NetworkConfig{{MAC: "aa:bb:cc:dd:ee:00"}}}
	srv := newFCStub(t, fcVMConfig{Drives: []fcDrive{{DriveID: "drive_0"}, {DriveID: hotDiskIDPrefix + "scratch", PathOnHost: "/vols/s.raw"}}})
	err := refuseUnrecordedDevices(t.Context(), srv.client, rec)
	if err == nil || !strings.Contains(err.Error(), `"scratch"`) {
		t.Fatalf("err = %v, want the hot-attached disk named", err)
	}
	srv = newFCStub(t, fcVMConfig{NetworkInterfaces: []fcNetworkInterface{{IfaceID: "eth0"}, {IfaceID: "eth1"}}})
	if err := refuseUnrecordedDevices(t.Context(), srv.client, rec); !errors.Is(err, hypervisor.ErrStateConflict) || !strings.Contains(err.Error(), "rerun vm net") {
		t.Fatalf("err = %v, want a NIC added after the record refused", err)
	}
	if got := hotAttachedDisks(&fcVMConfig{Drives: []fcDrive{{DriveID: "drive_1"}}}); got != nil {
		t.Fatalf("create-path drives listed as hot-attached: %+v", got)
	}
}

func TestConvergeOrphanedPause(t *testing.T) {
	srv := newFCStub(t, fcVMConfig{})
	srv.setState(vmStatePaused)
	if err := convergeOrphanedPause(t.Context(), srv.client, "vm1"); err != nil {
		t.Fatalf("convergeOrphanedPause: %v", err)
	}
	if srv.resumes() != 1 {
		t.Fatalf("resumes = %d, want the orphaned pause resumed once", srv.resumes())
	}
	if err := convergeOrphanedPause(t.Context(), srv.client, "vm1"); err != nil || srv.resumes() != 1 {
		t.Fatalf("running VM must be left alone: err=%v resumes=%d", err, srv.resumes())
	}
}

func TestSnapshotPauseLandsWhenCanceledMidRequest(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	srv := newFCStub(t, fcVMConfig{})
	srv.onPause = cancel

	if err := (&Firecracker{}).snapshotSpec(ctx).Pause(&hypervisor.VMRecord{}, srv.client); err != nil {
		t.Fatalf("Pause: %v, want success so the capture skeleton resumes the guest it paused", err)
	}
}

func TestRemoveNICWaitsForGuestRelease(t *testing.T) {
	srv := newFCStub(t, fcVMConfig{NetworkInterfaces: []fcNetworkInterface{{IfaceID: "eth0"}, {IfaceID: "eth1"}}})
	srv.releaseAfter(2)
	if err := (fcNICOps{hc: srv.client}).RemoveNIC(t.Context(), "eth1"); err != nil {
		t.Fatalf("RemoveNIC: %v", err)
	}
	cfg, err := getVMConfig(t.Context(), srv.client)
	if err != nil {
		t.Fatalf("getVMConfig: %v", err)
	}
	if cfg.hasNIC("eth1") || !cfg.hasNIC("eth0") {
		t.Fatalf("nics = %+v, want RemoveNIC to return only after eth1 left the config", cfg.NetworkInterfaces)
	}
}

func TestRemoveNICReportsAnUnreleasedDevice(t *testing.T) {
	srv := newFCStub(t, fcVMConfig{NetworkInterfaces: []fcNetworkInterface{{IfaceID: "eth1"}}})
	srv.releaseAfter(-1)
	ctx, cancel := context.WithTimeout(t.Context(), 500*time.Millisecond)
	defer cancel()
	if err := (fcNICOps{hc: srv.client}).RemoveNIC(ctx, "eth1"); !errors.Is(err, hypervisor.ErrEjectPending) {
		t.Fatalf("err = %v, want ErrEjectPending", err)
	}
}

func TestBuildMachineConfig(t *testing.T) {
	rec := &hypervisor.VMRecord{Config: types.VMConfig{CPU: 2, Memory: 1 << 30}}
	mmio, err := json.Marshal(buildMachineConfig(rec))
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	if strings.Contains(string(mmio), "pcie_hotplug_ports") || !strings.Contains(string(mmio), `"mem_size_mib":1024`) {
		t.Fatalf("mmio machine-config = %s, want no root ports", mmio)
	}
	rec.Config.PCI = true
	if got := buildMachineConfig(rec).PCIeHotplugPorts; got != pcieHotplugPorts {
		t.Fatalf("pci root ports = %d, want %d", got, pcieHotplugPorts)
	}
}

func TestRunningView(t *testing.T) {
	root := fcDrive{DriveID: "drive_0", PathOnHost: "/layer.erofs"}
	hot := fcDrive{DriveID: hotDiskIDPrefix + "scratch", PathOnHost: "/vols/s.raw", IsReadOnly: true}
	hotAttached := []disk.Attached{{ID: hot.DriveID, Name: "scratch", Path: "/vols/s.raw", ReadOnly: true}}
	ballooned := fcVMConfig{Drives: []fcDrive{root, hot}, Balloon: &fcBalloon{AmountMiB: 128}}
	status := &balloon.Status{Target: 128 << 20, Default: 256 << 20}
	tests := []struct {
		name        string
		state       types.VMState
		pci         bool
		cfg         fcVMConfig
		down        bool
		wantDisks   []disk.Attached
		wantBalloon *balloon.Status
		wantNil     bool
		wantErr     bool
	}{
		{name: "pci with a hot disk and a balloon", state: types.VMStateRunning, pci: true, cfg: ballooned, wantDisks: hotAttached, wantBalloon: status},
		{name: "mmio with a balloon reads no disks", state: types.VMStateRunning, cfg: ballooned, wantBalloon: status},
		{name: "pci without a balloon", state: types.VMStateRunning, pci: true, cfg: fcVMConfig{Drives: []fcDrive{root}}},
		{name: "a VMM that does not answer", state: types.VMStateRunning, pci: true, down: true, wantErr: true},
		{name: "a VM that is not running", state: types.VMStateCreated, pci: true, cfg: ballooned, wantNil: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			fc := newTestFC(t)
			const id = "running-view"
			runDir, err := os.MkdirTemp("/tmp", "fc-view-")
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = os.RemoveAll(runDir) })
			if err := fc.ReserveVM(t.Context(), id, &types.VMConfig{Name: id, CPU: 1, Memory: 1 << 30, PCI: tt.pci}, nil, runDir, runDir); err != nil {
				t.Fatal(err)
			}
			if err := fc.UpdateRecord(t.Context(), id, func(rec *hypervisor.VMRecord) error {
				rec.State = tt.state
				return nil
			}); err != nil {
				t.Fatal(err)
			}
			sock := hypervisor.SocketPath(runDir)
			if !tt.down {
				mux := http.NewServeMux()
				mux.HandleFunc("GET /vm/config", func(w http.ResponseWriter, _ *http.Request) { _ = json.MarshalWrite(w, tt.cfg) })
				serveOnSocket(t, sock, mux)
			}
			startFakeVMM(t, fc, runDir, sock)

			view, err := fc.RunningView(t.Context(), id)
			if (err != nil) != tt.wantErr {
				t.Fatalf("RunningView error = %v, want error %v", err, tt.wantErr)
			}
			if tt.wantErr || tt.wantNil {
				if view != nil {
					t.Fatalf("view = %+v, want nil", view)
				}
				return
			}
			if view == nil {
				t.Fatal("view = nil, want a view")
			}
			if !slices.Equal(view.Disks, tt.wantDisks) || !reflect.DeepEqual(view.Balloon, tt.wantBalloon) {
				t.Errorf("view = %+v, want disks %+v and balloon %+v", view, tt.wantDisks, tt.wantBalloon)
			}
		})
	}
}

type fcStub struct {
	client *http.Client
	sock   string
	mu     sync.Mutex
	cfg    fcVMConfig
	state  string
	puts   map[string]string
	dels   []string
	resume int
	events []string

	release int
	pending []string
	onPause func()
}

func (s *fcStub) put(endpoint string) string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.puts[endpoint]
}

func (s *fcStub) deleted() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return slices.Clone(s.dels)
}

func (s *fcStub) resumes() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.resume
}

func (s *fcStub) releaseAfter(reads int) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.release = reads
}

func (s *fcStub) setState(state string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.state = state
}

func (s *fcStub) handleDevice(w http.ResponseWriter, r *http.Request) {
	s.mu.Lock()
	defer s.mu.Unlock()
	switch r.Method {
	case http.MethodPut:
		body, _ := io.ReadAll(r.Body)
		s.puts[r.URL.Path] = string(body)
		if strings.HasPrefix(r.URL.Path, "/network-interfaces/") {
			var n fcNetworkInterface
			_ = json.Unmarshal(body, &n)
			s.cfg.NetworkInterfaces = append(s.cfg.NetworkInterfaces, n)
		} else {
			var d fcDrive
			_ = json.Unmarshal(body, &d)
			s.cfg.Drives = append(s.cfg.Drives, d)
		}
	case http.MethodDelete:
		s.dels = append(s.dels, r.URL.Path)
		id := path.Base(r.URL.Path)
		if s.release == 0 {
			s.drop(id)
		} else {
			s.pending = append(s.pending, id)
		}
	default:
		http.Error(w, r.Method, http.StatusMethodNotAllowed)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func (s *fcStub) drop(id string) {
	s.cfg.NetworkInterfaces = slices.DeleteFunc(s.cfg.NetworkInterfaces, func(n fcNetworkInterface) bool { return n.IfaceID == id })
	s.cfg.Drives = slices.DeleteFunc(s.cfg.Drives, func(d fcDrive) bool { return d.DriveID == id })
}

func (s *fcStub) serveConfig(w http.ResponseWriter, _ *http.Request) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if len(s.pending) > 0 && s.release > 0 {
		s.release--
		if s.release == 0 {
			for _, id := range s.pending {
				s.drop(id)
			}
			s.pending = nil
		}
	}
	_ = json.MarshalWrite(w, s.cfg)
}

func newFCStub(t *testing.T, cfg fcVMConfig) *fcStub {
	t.Helper()
	s := &fcStub{cfg: cfg, state: vmStateRunning, puts: map[string]string{}}
	mux := http.NewServeMux()
	mux.HandleFunc("GET /{$}", func(w http.ResponseWriter, _ *http.Request) {
		s.mu.Lock()
		defer s.mu.Unlock()
		_ = json.MarshalWrite(w, fcInstanceInfo{State: s.state})
	})
	mux.HandleFunc("GET /vm/config", s.serveConfig)
	mux.HandleFunc("/vm", func(w http.ResponseWriter, r *http.Request) {
		s.mu.Lock()
		defer s.mu.Unlock()
		var req map[string]string
		_ = json.UnmarshalRead(r.Body, &req)
		if req["state"] == vmStateResumed {
			s.resume++
			s.state = vmStateRunning
			s.events = append(s.events, "resume")
		}
		if req["state"] == vmStatePaused && s.onPause != nil {
			s.onPause()
		}
		w.WriteHeader(http.StatusNoContent)
	})
	mux.HandleFunc("PATCH /balloon", func(w http.ResponseWriter, r *http.Request) {
		s.mu.Lock()
		defer s.mu.Unlock()
		body, _ := io.ReadAll(r.Body)
		s.puts[r.URL.Path] = string(body)
		s.events = append(s.events, "balloon")
		_ = json.Unmarshal(body, s.cfg.Balloon)
		w.WriteHeader(http.StatusNoContent)
	})
	mux.HandleFunc("/drives/", s.handleDevice)
	mux.HandleFunc("/network-interfaces/", s.handleDevice)
	dir, err := os.MkdirTemp("", "fc")
	if err != nil {
		t.Fatalf("socket dir: %v", err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(dir) })
	s.sock = filepath.Join(dir, "api.sock")
	serveOnSocket(t, s.sock, mux)
	s.client = utils.NewSocketHTTPClient(s.sock)
	return s
}

func serveOnSocket(t *testing.T, sock string, h http.Handler) {
	t.Helper()
	srv := httptest.NewUnstartedServer(h)
	_ = srv.Listener.Close()
	ln, err := net.Listen("unix", sock)
	if err != nil {
		t.Fatalf("listen %s: %v", sock, err)
	}
	srv.Listener = ln
	srv.Start()
	t.Cleanup(srv.Close)
}

func startFakeVMM(t *testing.T, fc *Firecracker, runDir, sock string) {
	t.Helper()
	cmd := exec.Command("bash", "-c", fmt.Sprintf("exec -a %s tail -f /dev/null %q", fc.Conf.BinaryName(), sock))
	if err := cmd.Start(); err != nil {
		t.Fatalf("start fake VMM: %v", err)
	}
	t.Cleanup(func() {
		_ = cmd.Process.Kill()
		_ = cmd.Wait()
	})
	if err := utils.WaitFor(t.Context(), 2*time.Second, 10*time.Millisecond, func() (bool, error) {
		return utils.VerifyProcessCmdline(cmd.Process.Pid, sock), nil
	}); err != nil {
		t.Fatalf("fake VMM never execed: %v", err)
	}
	if err := utils.WritePIDFile(fc.PIDFilePath(runDir), cmd.Process.Pid); err != nil {
		t.Fatalf("write pidfile: %v", err)
	}
}
