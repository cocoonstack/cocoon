package hypervisor

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/cocoonstack/cocoon/cgroup"
	"github.com/cocoonstack/cocoon/meta"
	"github.com/cocoonstack/cocoon/types"
	"github.com/cocoonstack/cocoon/utils"
)

func TestSetCPUWeight(t *testing.T) {
	tests := []struct {
		name      string
		state     types.VMState
		weight    int
		wantScope string
		wantErr   string
		wantIs    error
	}{
		{name: "running", state: types.VMStateRunning, weight: 400, wantScope: "400"},
		{name: "zero restores the vCPU count", state: types.VMStateRunning, wantScope: "4"},
		{name: "stopped has no scope", state: types.VMStateStopped, weight: 400},
		{name: "a running record whose VMM and scope are gone", state: types.VMStateRunning, weight: 400},
		{name: "creating", state: types.VMStateCreating, weight: 400, wantScope: "25", wantErr: "still being created", wantIs: ErrStateConflict},
		{name: "above the kernel's range", state: types.VMStateRunning, weight: 10001, wantScope: "25", wantErr: "--cpu-weight must be 1..10000", wantIs: utils.ErrInvalid},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			b := newWeightTestBackend(t, tt.state)
			if tt.wantScope != "" {
				seedWeightScope(t, b)
			}

			vm, err := b.SetCPUWeight(t.Context(), "vm1", tt.weight)

			wantRecord := tt.weight
			if tt.wantErr != "" {
				wantRecord = 25
				if err == nil || !strings.Contains(err.Error(), tt.wantErr) || !errors.Is(err, tt.wantIs) {
					t.Fatalf("SetCPUWeight = %v, want %v with %q", err, tt.wantIs, tt.wantErr)
				}
			} else if err != nil || vm.Config.CPUWeight != tt.weight {
				t.Fatalf("SetCPUWeight = %+v, %v; want weight %d", vm, err, tt.weight)
			}
			if got := recordOf(t, b, "vm1").Config.CPUWeight; got != wantRecord {
				t.Errorf("recorded weight %d, want %d", got, wantRecord)
			}
			if got := scopeWeight(t, b); got != tt.wantScope {
				t.Errorf("scope weight %q, want %q", got, tt.wantScope)
			}
		})
	}
}

func TestSetCPUWeightRefusesALiveVMMWithoutItsScope(t *testing.T) {
	b, id := newHibernateTestVM(t)
	if _, err := b.SetCPUWeight(t.Context(), id, 400); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("SetCPUWeight = %v, want ErrNotExist", err)
	}
	if got := recordOf(t, b, id).Config.CPUWeight; got != 0 {
		t.Errorf("recorded weight %d for a VMM that never got it", got)
	}
}

func TestSetCPUWeightWritesTheScopeBeforeTheRecord(t *testing.T) {
	b := newWeightTestBackend(t, types.VMStateRunning)
	seedWeightScope(t, b)
	store := b.Meta
	b.Meta = busyStore{store}

	_, err := b.SetCPUWeight(t.Context(), "vm1", 400)

	b.Meta = store
	if !errors.Is(err, meta.ErrBusy) {
		t.Fatalf("SetCPUWeight = %v, want ErrBusy", err)
	}
	if scope, record := scopeWeight(t, b), recordOf(t, b, "vm1").Config.CPUWeight; scope != "400" || record != 25 {
		t.Fatalf("scope %q, record %d; want the record to keep 25 so a caller sees the difference", scope, record)
	}
}

func newWeightTestBackend(t *testing.T, state types.VMState) *Backend {
	t.Helper()
	b, _ := newMeteringTestBackend(t)
	seedVMRecord(t, b, "vm1", 4, 1<<30, 10<<30, true)
	if err := b.UpdateRecord(t.Context(), "vm1", func(r *VMRecord) error {
		r.State, r.Config.CPUWeight = state, 25
		return nil
	}); err != nil {
		t.Fatalf("seed the weight: %v", err)
	}
	return b
}

func seedWeightScope(t *testing.T, b *Backend) {
	t.Helper()
	dir := cgroup.ScopeDir(b.Conf.CgroupParentDir(), "vm1")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatalf("make the scope: %v", err)
	}
	writeRunFile(t, filepath.Join(dir, "cpu.weight"), "25")
}

func scopeWeight(t *testing.T, b *Backend) string {
	t.Helper()
	got, err := os.ReadFile(filepath.Join(cgroup.ScopeDir(b.Conf.CgroupParentDir(), "vm1"), "cpu.weight"))
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("read the scope weight: %v", err)
	}
	return string(got)
}
