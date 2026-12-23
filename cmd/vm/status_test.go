package vm

import (
	"context"
	"encoding/json/v2"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/cocoonstack/cocoon/api"
	"github.com/cocoonstack/cocoon/cgroup"
	"github.com/cocoonstack/cocoon/cmd/cliutil"
	"github.com/cocoonstack/cocoon/cmd/cliutil/clitest"
	"github.com/cocoonstack/cocoon/config"
	"github.com/cocoonstack/cocoon/types"
)

func TestMatchesFilter(t *testing.T) {
	vm := &types.VM{
		ID: "abcdef123456",
		Config: types.VMConfig{
			Name: "demo-vm",
		},
	}

	tests := []struct {
		name    string
		filters []string
		want    bool
	}{
		{name: "match exact id", filters: []string{"abcdef123456"}, want: true},
		{name: "match exact name", filters: []string{"demo-vm"}, want: true},
		{name: "match id prefix with enough chars", filters: []string{"abc"}, want: true},
		{name: "reject short prefix", filters: []string{"ab"}, want: false},
		{name: "reject unrelated", filters: []string{"other"}, want: false},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := matchesFilter(vm, tt.filters); got != tt.want {
				t.Fatalf("matchesFilter(%v) = %v, want %v", tt.filters, got, tt.want)
			}
		})
	}
}

func TestVMIPsAndEventSnapshot(t *testing.T) {
	now := time.Now()
	vms := []*types.VM{
		{
			ID: "2",
			Config: types.VMConfig{
				Name:   "later",
				CPU:    2,
				Memory: 2 << 30,
				Image:  "img-b",
			},
			CreatedAt: now,
		},
		{
			ID: "1",
			Config: types.VMConfig{
				Name:   "earlier",
				CPU:    1,
				Memory: 1 << 30,
				Image:  "img-a",
			},
			CreatedAt: now.Add(-time.Minute),
			NetworkConfigs: []*types.NetworkConfig{
				{Network: &types.Network{IP: "10.0.0.2"}},
				{Network: &types.Network{IP: "10.0.0.3"}},
			},
		},
	}

	if got := vmIPs(vms[1]); got != "10.0.0.2,10.0.0.3" {
		t.Fatalf("vmIPs() = %q, want %q", got, "10.0.0.2,10.0.0.3")
	}

	snap := takeSnapshot(vms[1], "running")
	if snap.id != "1" || snap.name != "earlier" || snap.image != "img-a" {
		t.Fatalf("takeSnapshot() = %+v", snap)
	}
	for field, change := range map[string]func(*types.VM){
		"storage":                     func(vm *types.VM) { vm.Config.Storage += 10 << 30 },
		"cpu weight":                  func(vm *types.VM) { vm.Config.CPUWeight = 400 },
		"a NIC without a recorded IP": func(vm *types.VM) { vm.NetworkConfigs = append(vm.NetworkConfigs, &types.NetworkConfig{}) },
	} {
		changed := *vms[1]
		change(&changed)
		if takeSnapshot(&changed, "running") == snap {
			t.Errorf("a change of %s alone leaves the event snapshot equal, so vm status --event stays silent", field)
		}
	}
}

func TestRenderVMList(t *testing.T) {
	vm := &types.VM{
		ID:        "abc",
		Config:    types.VMConfig{Name: "demo", CPU: 1, Memory: 1 << 30, Image: "img"},
		CreatedAt: time.Now(),
	}

	tests := []struct {
		name    string
		views   []api.VMView
		format  string
		want    string
		notWant string
	}{
		{name: "empty table → No VMs found", views: nil, format: "", want: "No VMs found."},
		{name: "empty json → []", views: nil, format: "json", want: "[]"},
		{name: "table with vm contains name", views: []api.VMView{{VM: vm}}, format: "", want: "demo"},
		{name: "json with vm contains id", views: []api.VMView{{VM: vm}}, format: "json", want: `"id": "abc"`},
		{name: "table mode skips json marker", views: []api.VMView{{VM: vm}}, format: "", notWant: `"id":`},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			out := clitest.CaptureStdout(t, func() {
				if err := renderVMList(tt.views, tt.format, t.TempDir()); err != nil {
					t.Fatalf("renderVMList: %v", err)
				}
			})
			if tt.want != "" && !strings.Contains(out, tt.want) {
				t.Errorf("output %q does not contain %q", out, tt.want)
			}
			if tt.notWant != "" && strings.Contains(out, tt.notWant) {
				t.Errorf("output %q unexpectedly contains %q", out, tt.notWant)
			}
		})
	}
}

func TestApplyFilters(t *testing.T) {
	vms := []*types.VM{
		{ID: "abcdef123456", Config: types.VMConfig{Name: "alpha"}},
		{ID: "beadbeef0000", Config: types.VMConfig{Name: "beta"}},
	}
	tests := []struct {
		name    string
		filters []string
		wantIDs []string
	}{
		{name: "no filter returns all", filters: nil, wantIDs: []string{"abcdef123456", "beadbeef0000"}},
		{name: "exact name", filters: []string{"alpha"}, wantIDs: []string{"abcdef123456"}},
		{name: "id prefix", filters: []string{"bead"}, wantIDs: []string{"beadbeef0000"}},
		{name: "multi filter union", filters: []string{"alpha", "bead"}, wantIDs: []string{"abcdef123456", "beadbeef0000"}},
		{name: "no match", filters: []string{"zzz"}, wantIDs: nil},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := applyFilters(vms, tt.filters)
			gotIDs := make([]string, 0, len(got))
			for _, vm := range got {
				gotIDs = append(gotIDs, vm.ID)
			}
			if !slices.Equal(gotIDs, tt.wantIDs) {
				t.Errorf("applyFilters(%v) = %v, want %v", tt.filters, gotIDs, tt.wantIDs)
			}
		})
	}
}

func TestVMEventCarriesStale(t *testing.T) {
	vm := &types.VM{ID: "v1", State: types.VMStateStopped}
	out, err := json.Marshal(vmEvent{Event: "MODIFIED", VM: api.VMView{VM: vm, Stale: true}})
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{`"event":"MODIFIED"`, `"vm":{"id":"v1"`, `"state":"stopped"`, `"stale":true`} {
		if !strings.Contains(string(out), want) {
			t.Errorf("json %s lacks %s", out, want)
		}
	}
	if out, _ = json.Marshal(vmEvent{Event: "ADDED", VM: api.VMView{VM: vm}}); strings.Contains(string(out), "stale") {
		t.Errorf("a live record must not carry a stale key: %s", out)
	}
}

func TestStatusWatchRefreshesThrottlingWithoutVMChanges(t *testing.T) {
	scopeDir := t.TempDir()
	statDir := cgroup.ScopeDir(scopeDir, "vm-1")
	if err := os.MkdirAll(statDir, 0o750); err != nil {
		t.Fatalf("create scope: %v", err)
	}
	statPath := filepath.Join(statDir, "cpu.stat")
	if err := os.WriteFile(statPath, []byte("nr_throttled 1\nthrottled_usec 1000\n"), 0o600); err != nil {
		t.Fatalf("write initial cpu.stat: %v", err)
	}

	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	var writeErr error
	lister := &statusWatchLister{
		vm: &types.VM{ID: "vm-1", State: types.VMStateRunning, PID: os.Getpid()},
		onList: func(n int) {
			if n == 2 {
				writeErr = os.WriteFile(statPath, []byte("nr_throttled 2\nthrottled_usec 2000\n"), 0o600)
				cancel()
			}
		},
	}
	tick := make(chan time.Time, 1)
	tick <- time.Now()
	out := clitest.CaptureStdout(t, func() {
		statusRefreshLoop(ctx, lister.list, nil, nil, tick, true, scopeDir)
	})
	if writeErr != nil {
		t.Fatalf("update cpu.stat: %v", writeErr)
	}
	if strings.Contains(out, "Every ") {
		t.Errorf("watch header %q names an interval", strings.SplitN(out, "\n", 2)[0])
	}
	for _, want := range []string{"1/1ms", "2/2ms"} {
		if !strings.Contains(out, want) {
			t.Errorf("watch output %q lacks %q", out, want)
		}
	}
	if got := strings.Count(out, "\033[H\033[2J"); got != 2 {
		t.Errorf("screen redraws = %d, want 2", got)
	}
}

func TestStatusEventSkipsATickWhoseListFailed(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	lister := failingLister(cancel)
	var events []string
	statusEventDiffLoop(ctx, lister.list, nil, nil, twoTicks(), eventEmitter{
		emit: func(event string, snap vmSnapshot, _ api.VMView) { events = append(events, event+" "+snap.id) },
	})
	if lister.calls != 3 {
		t.Fatalf("list calls = %d, want 3", lister.calls)
	}
	if want := []string{"ADDED vm-1"}; !slices.Equal(events, want) {
		t.Errorf("events = %v, want %v", events, want)
	}
}

func TestStatusWatchSkipsATickWhoseListFailed(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	lister := failingLister(cancel)
	out := clitest.CaptureStdout(t, func() {
		statusRefreshLoop(ctx, lister.list, nil, nil, twoTicks(), true, t.TempDir())
	})
	if lister.calls != 3 {
		t.Fatalf("list calls = %d, want 3", lister.calls)
	}
	if strings.Contains(out, "No VMs found.") {
		t.Errorf("a failed list rendered as an empty one: %q", out)
	}
	if got := strings.Count(out, "\033[H\033[2J"); got != 2 {
		t.Errorf("screen redraws = %d, want 2", got)
	}
}

func TestStatusRejectsWatchWithJSON(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	dir := t.TempDir()
	conf := &config.Config{RootDir: dir, RunDir: filepath.Join(dir, "run"), LogDir: filepath.Join(dir, "log")}
	h := Handler{ConfProvider: func() *config.Config { return conf }}
	status := vmSubcommand(t, h, "status", "--watch", "--format", cliutil.FormatJSON)
	status.SetContext(ctx)
	var runErr error
	out := clitest.CaptureStdout(t, func() { runErr = h.Status(status, nil) })
	if runErr == nil || !strings.Contains(runErr.Error(), "--event") {
		t.Fatalf("err = %v, want a rejection naming --event", runErr)
	}
	if out != "" {
		t.Errorf("rejected status printed %q, want nothing", out)
	}
}

type statusWatchLister struct {
	vm     *types.VM
	onList func(int)
	failOn int
	calls  int
}

func (l *statusWatchLister) list(context.Context) ([]*types.VM, error) {
	l.calls++
	l.onList(l.calls)
	if l.calls == l.failOn {
		return nil, errors.New("database is locked")
	}
	return []*types.VM{l.vm}, nil
}

func failingLister(cancel context.CancelFunc) *statusWatchLister {
	return &statusWatchLister{
		vm:     &types.VM{ID: "vm-1", State: types.VMStateRunning, PID: os.Getpid()},
		failOn: 2,
		onList: func(n int) {
			if n == 3 {
				cancel()
			}
		},
	}
}

func twoTicks() <-chan time.Time {
	tick := make(chan time.Time, 2)
	tick <- time.Now()
	tick <- time.Now()
	return tick
}
