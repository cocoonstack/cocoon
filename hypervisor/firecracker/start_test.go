package firecracker

import (
	"encoding/json/v2"
	"net/http"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/cocoonstack/cocoon/hypervisor"
	"github.com/cocoonstack/cocoon/types"
)

func TestStartCompletesInterruptedConfiguration(t *testing.T) {
	for _, state := range []types.VMState{types.VMStateCreated, types.VMStateRunning} {
		t.Run(string(state), func(t *testing.T) {
			fc := newTestFC(t)
			const id = "interrupted-start"
			runDir := reserveVM(t, fc, &types.VMConfig{Name: id, CPU: 1, Memory: 128 << 20, NoBalloon: true}, state)

			var mu sync.Mutex
			liveState := vmStateNotStarted
			fail := true
			var puts []string
			sock := hypervisor.SocketPath(runDir)
			serveOnSocket(t, sock, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				mu.Lock()
				defer mu.Unlock()
				if r.Method == http.MethodGet && r.URL.Path == "/" {
					_ = json.MarshalWrite(w, fcInstanceInfo{State: liveState})
					return
				}
				if r.Method != http.MethodPut || liveState != vmStateNotStarted {
					http.Error(w, "unexpected request", http.StatusBadRequest)
					return
				}
				puts = append(puts, r.URL.Path)
				if fail && r.URL.Path == "/vsock" {
					http.Error(w, "configuration failed", http.StatusBadRequest)
					return
				}
				if r.URL.Path == "/actions" {
					var action fcAction
					if err := json.UnmarshalRead(r.Body, &action); err != nil || action.ActionType != actionInstanceStart {
						http.Error(w, "expected InstanceStart", http.StatusBadRequest)
						return
					}
					liveState = vmStateRunning
				}
				w.WriteHeader(http.StatusNoContent)
			}))
			startFakeVMM(t, fc, runDir, sock)

			if err := fc.startOne(t.Context(), id, nil); err == nil {
				t.Fatal("start succeeded without completing configuration")
			}
			if gen, err := fc.ReconcileToRunning(t.Context(), id); err != nil || gen != 0 {
				t.Fatalf("reconcile adopted a VMM that was never started: gen=%d err=%v", gen, err)
			}
			rec, err := fc.LoadRecord(t.Context(), id)
			if err != nil || rec.State != state {
				t.Fatalf("failed start: state=%s err=%v, want %s", rec.State, err, state)
			}
			mu.Lock()
			fail = false
			mu.Unlock()
			for range 2 {
				if err := fc.startOne(t.Context(), id, nil); err != nil {
					t.Fatalf("retry start: %v", err)
				}
			}
			rec, err = fc.LoadRecord(t.Context(), id)
			if err != nil || rec.State != types.VMStateRunning {
				t.Fatalf("completed start: state=%s err=%v, want running", rec.State, err)
			}
			mu.Lock()
			defer mu.Unlock()
			want := []string{"/machine-config", "/entropy", "/vsock", "/machine-config", "/entropy", "/vsock", "/actions"}
			if liveState != vmStateRunning || !slices.Equal(puts, want) {
				t.Fatalf("state=%s requests=%v, want running and %v", liveState, puts, want)
			}
		})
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
