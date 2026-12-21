package api

import (
	"context"
	"encoding/json/v2"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/cocoonstack/cocoon/extend/balloon"
	"github.com/cocoonstack/cocoon/extend/disk"
	"github.com/cocoonstack/cocoon/hypervisor"
	"github.com/cocoonstack/cocoon/types"
	"github.com/cocoonstack/cocoon/utils"
)

func TestVMViewsListsOldestFirstAndMarksAGoneVMMStale(t *testing.T) {
	now := time.Now()
	views := VMViews([]*types.VM{
		{ID: "later", State: types.VMStateStopped, CreatedAt: now},
		{ID: "earlier", State: types.VMStateRunning, SocketPath: "/run/x.sock", CreatedAt: now.Add(-time.Minute)},
	})
	if views[0].ID != "earlier" || views[1].ID != "later" {
		t.Fatalf("order = %s, %s; want earlier, later", views[0].ID, views[1].ID)
	}
	if !views[0].Stale || views[0].State != types.VMStateStopped || views[0].SocketPath != "" {
		t.Errorf("a running record without a VMM = %+v, want stopped, stale and no socket", views[0])
	}
	if views[1].Stale {
		t.Error("a stopped record reads stale")
	}
}

func TestResolveVMIDTakesAFullIDOrAnExactName(t *testing.T) {
	conf := testConf(t)
	id := reserveVM(t, conf, func(*hypervisor.VMRecord) {})
	for _, ref := range []string{id, "vm-" + id[:8]} {
		if got, err := ResolveVMID(t.Context(), conf, ref); err != nil || got != id {
			t.Errorf("ResolveVMID(%q) = %q, %v; want %q", ref, got, err, id)
		}
	}
	if _, err := ResolveVMID(t.Context(), conf, id[:8]); !errors.Is(err, hypervisor.ErrNotFound) || err.Error() != "vm "+id[:8]+": vm not found" {
		t.Errorf("ResolveVMID(prefix) = %v, want ErrNotFound", err)
	}
}

func TestReadRunningReportsWhatTheVMMHolds(t *testing.T) {
	readErr := errors.New("vmm socket closed")
	status := &balloon.Status{Target: 1}
	disks := []disk.Attached{{ID: "d", Name: "d", Path: "/d"}}
	tests := []struct {
		name        string
		hyper       hypervisor.Hypervisor
		wantErr     error
		wantDevices *attachedDevices
		wantBalloon *balloon.Status
	}{
		{name: "a viewer that fails", hyper: viewerHyper{err: readErr}, wantErr: readErr},
		{name: "a viewer that reads nothing", hyper: viewerHyper{}},
		{name: "a viewer with a balloon and nothing attached", hyper: viewerHyper{view: &hypervisor.RunningView{Balloon: status}}, wantBalloon: status},
		{name: "a viewer with a disk and a balloon", hyper: viewerHyper{view: &hypervisor.RunningView{Disks: disks, Balloon: status}}, wantDevices: &attachedDevices{Disks: disks}, wantBalloon: status},
		{name: "a disk list that fails", hyper: listerHyper{diskErr: readErr}, wantErr: readErr},
		{name: "a balloon read that fails drops the disks it read", hyper: listerHyper{disks: disks, balloonErr: readErr}, wantErr: readErr},
		{name: "a disk list and a balloon", hyper: listerHyper{disks: disks, balloon: status}, wantDevices: &attachedDevices{Disks: disks}, wantBalloon: status},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			devices, bal, err := readRunning(t.Context(), tt.hyper, "vm")
			if !errors.Is(err, tt.wantErr) {
				t.Fatalf("err = %v, want %v", err, tt.wantErr)
			}
			if !reflect.DeepEqual(devices, tt.wantDevices) || bal != tt.wantBalloon {
				t.Errorf("devices = %+v, balloon = %+v; want %+v, %+v", devices, bal, tt.wantDevices, tt.wantBalloon)
			}
		})
	}
}

func TestInspectVMReadsNothingFromAStaleRecord(t *testing.T) {
	conf := testConf(t)
	id := reserveVM(t, conf, func(r *hypervisor.VMRecord) { r.State = types.VMStateRunning })

	got, err := InspectVM(t.Context(), conf, id)
	if err != nil {
		t.Fatalf("InspectVM: %v", err)
	}
	if got.State != types.VMStateStopped || !got.Stale || got.AttachedDevices != nil || got.Balloon != nil || got.VMMReadError != "" {
		t.Errorf("view = %+v, want a stopped, stale record with no blocks and no read error", got)
	}
	if out := marshalView(t, got); strings.Contains(out, `"vmm_read_error"`) {
		t.Errorf("view without a read error prints %s", out)
	}
}

func TestInspectVMMarksARunningVMWhoseVMMDoesNotAnswer(t *testing.T) {
	conf := testConf(t)
	runDir := startFakeVMM(t)
	id := reserveVM(t, conf, func(r *hypervisor.VMRecord) {
		r.State = types.VMStateRunning
		r.RunDir = runDir
	})

	got, err := InspectVM(t.Context(), conf, id)
	if err != nil {
		t.Fatalf("InspectVM: %v", err)
	}
	if got.State != types.VMStateRunning || got.Stale || got.AttachedDevices != nil || got.Balloon != nil || got.VMMReadError == "" {
		t.Fatalf("view = %+v, want a running record with no blocks and a read error", got)
	}
	out := marshalView(t, got)
	if !strings.Contains(out, `"vmm_read_error"`) || strings.Contains(out, `"attached_devices":`) || strings.Contains(out, `"balloon":`) {
		t.Errorf("view prints %s, want vmm_read_error and neither block", out)
	}
}

type viewerHyper struct {
	hypervisor.Hypervisor
	view *hypervisor.RunningView
	err  error
}

func (h viewerHyper) RunningView(context.Context, string) (*hypervisor.RunningView, error) {
	return h.view, h.err
}

type listerHyper struct {
	hypervisor.Hypervisor
	disks      []disk.Attached
	diskErr    error
	balloon    *balloon.Status
	balloonErr error
}

func (h listerHyper) DiskList(context.Context, string) ([]disk.Attached, error) {
	return h.disks, h.diskErr
}

func (h listerHyper) BalloonStatus(context.Context, string) (*balloon.Status, error) {
	return h.balloon, h.balloonErr
}

func (h listerHyper) BalloonResize(context.Context, string, balloon.Spec) (balloon.Status, error) {
	return balloon.Status{}, nil
}

func startFakeVMM(t *testing.T) string {
	t.Helper()
	runDir := filepath.Dir(shortSockPath(t, "run"))
	sock := hypervisor.SocketPath(runDir)
	cmd := exec.Command("bash", "-c", fmt.Sprintf("exec -a cloud-hypervisor tail -f /dev/null %q", sock))
	if err := cmd.Start(); err != nil {
		t.Fatalf("start fake VMM: %v", err)
	}
	t.Cleanup(func() {
		_ = cmd.Process.Kill()
		_ = cmd.Wait()
	})
	if err := utils.WaitFor(t.Context(), 5*time.Second, time.Millisecond, func() (bool, error) {
		return utils.VerifyProcessCmdline(cmd.Process.Pid, sock), nil
	}); err != nil {
		t.Fatalf("fake VMM never execed: %v", err)
	}
	if err := os.WriteFile(filepath.Join(runDir, "ch.pid"), []byte(strconv.Itoa(cmd.Process.Pid)), 0o600); err != nil {
		t.Fatalf("write pidfile: %v", err)
	}
	return runDir
}

func marshalView(t *testing.T, v *VMView) string {
	t.Helper()
	out, err := json.Marshal(v)
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	return string(out)
}
