package hypervisor

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/cocoonstack/cocoon/lock/vmlock"
	"github.com/cocoonstack/cocoon/meta/contracttest"
	"github.com/cocoonstack/cocoon/metering"
	"github.com/cocoonstack/cocoon/types"
	"github.com/cocoonstack/cocoon/utils"
)

func TestResize(t *testing.T) {
	const gib = int64(1) << 30
	tests := []struct {
		name    string
		prepare func(r *VMRecord)
		spec    ResizeSpec
		want    metering.Shape
		wantErr string
		wantIs  error
	}{
		{name: "cpu and memory", spec: ResizeSpec{CPU: 4, Memory: 8 * gib}, want: metering.Shape{CPU: 4, MemBytes: 8 * gib, StorageBytes: 20 * gib}},
		{name: "one field keeps the others", spec: ResizeSpec{Memory: 8 * gib}, want: metering.Shape{CPU: 2, MemBytes: 8 * gib, StorageBytes: 20 * gib}},
		{name: "the same size changes nothing", spec: ResizeSpec{CPU: 2, Memory: 4 * gib, Storage: 20 * gib}},
		{name: "an error record without a run still open", prepare: func(r *VMRecord) { r.State = types.VMStateError }, spec: ResizeSpec{CPU: 4}, want: metering.Shape{CPU: 4, MemBytes: 4 * gib, StorageBytes: 20 * gib}},
		{name: "running", prepare: func(r *VMRecord) { r.State, r.StartedAt = types.VMStateRunning, new(timeNow()) }, spec: ResizeSpec{CPU: 4}, wantErr: "not stopped", wantIs: ErrStateConflict},
		{name: "error with its compute interval open", prepare: func(r *VMRecord) { r.State, r.StartedAt = types.VMStateError, new(timeNow()) }, spec: ResizeSpec{CPU: 4}, wantErr: "not stopped", wantIs: ErrStateConflict},
		{name: "creating", prepare: func(r *VMRecord) { r.State = types.VMStateCreating }, spec: ResizeSpec{CPU: 4}, wantErr: "still being created", wantIs: ErrStateConflict},
		{name: "a smaller disk", spec: ResizeSpec{Storage: 10 * gib}, wantErr: "only grows", wantIs: utils.ErrInvalid},
		{name: "memory under the floor", spec: ResizeSpec{Memory: 256 << 20}, wantErr: "--memory must be at least 512M", wantIs: utils.ErrInvalid},
		{name: "more vCPUs than the host", spec: ResizeSpec{CPU: HostCPUCount() + 1}, wantErr: "exceeds host cores", wantIs: utils.ErrInvalid},
		{name: "one vCPU under a multi-queue NIC", prepare: func(r *VMRecord) { r.NetworkConfigs = []*types.NetworkConfig{{TAP: "tap0", NumQueues: 4}} }, spec: ResizeSpec{CPU: 1}, wantErr: "multi-queue NIC", wantIs: utils.ErrInvalid},
		{name: "one vCPU under a single-queue NIC", prepare: func(r *VMRecord) { r.NetworkConfigs = []*types.NetworkConfig{{TAP: "tap0", NumQueues: 2}} }, spec: ResizeSpec{CPU: 1}, want: metering.Shape{CPU: 1, MemBytes: 4 * gib, StorageBytes: 20 * gib}},
		{name: "a kept burst above the new quota", prepare: func(r *VMRecord) { r.Config.CPUBurstUs = 150000 }, spec: ResizeSpec{CPU: 1}, wantErr: "--cpu-burst-us", wantIs: utils.ErrInvalid},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			b, ledger := newMeteringTestBackend(t)
			seedVMRecord(t, b, "vm1", 2, 4*gib, 20*gib, true)
			if tt.prepare != nil {
				if err := b.UpdateRecord(t.Context(), "vm1", func(r *VMRecord) error { tt.prepare(r); return nil }); err != nil {
					t.Fatalf("prepare: %v", err)
				}
			}
			before := shapeFromConfig(recordOf(t, b, "vm1").Config)
			ledger.Reset()

			vm, err := b.Resize(t.Context(), "vm1", tt.spec)

			if _, statErr := os.Stat(vmlock.Path(b.Conf.RootDirPath(), "vm1")); !errors.Is(statErr, os.ErrNotExist) {
				t.Errorf("ops lock file after Resize: %v, want it gone", statErr)
			}
			after := shapeFromConfig(recordOf(t, b, "vm1").Config)
			if tt.wantErr != "" || tt.want == (metering.Shape{}) {
				if tt.wantErr != "" && (err == nil || !strings.Contains(err.Error(), tt.wantErr)) {
					t.Fatalf("Resize error = %v, want it to contain %q", err, tt.wantErr)
				}
				if tt.wantIs != nil && !errors.Is(err, tt.wantIs) {
					t.Fatalf("Resize error = %v, want errors.Is %v", err, tt.wantIs)
				}
				if tt.wantErr == "" && err != nil {
					t.Fatalf("Resize: %v", err)
				}
				if after != before || len(ledger.Entries()) != 0 {
					t.Errorf("record %+v (was %+v), ledger %+v; want both untouched", after, before, ledger.Entries())
				}
				return
			}
			if err != nil {
				t.Fatalf("Resize: %v", err)
			}
			if after != tt.want || shapeFromConfig(vm.Config) != tt.want {
				t.Errorf("record %+v, returned %+v, want %+v", after, shapeFromConfig(vm.Config), tt.want)
			}
			entries := ledger.Entries()
			if len(entries) != 2 {
				t.Fatalf("ledger %+v, want a storage stop and a storage start", entries)
			}
			stop, start := entries[0], entries[1]
			if stop.Kind != metering.KindVMStorageStop || stop.Shape != before || stop.Reason != metering.ReasonResize {
				t.Errorf("stop %+v, want vm.storage.stop at %+v with reason resize", stop, before)
			}
			if start.Kind != metering.KindVMStorageStart || start.Shape != tt.want || start.Reason != metering.ReasonResize || !start.EmittedAt.Equal(stop.EmittedAt) {
				t.Errorf("start %+v, want vm.storage.start at %+v with reason resize at the stop's time", start, tt.want)
			}
		})
	}
}

func TestResizeGrowsTheRawCOWAndItsFilesystem(t *testing.T) {
	requireTools(t, "mkfs.ext4", "e2fsck", "resize2fs", "dumpe2fs")
	const gib = int64(1) << 30
	b, _ := newMeteringTestBackend(t)
	cow := seedRawCOW(t, b, "vm1", 10*gib)
	if err := initCOWFilesystem(t.Context(), cow); err != nil {
		t.Fatalf("mkfs: %v", err)
	}

	for _, run := range []string{"first", "repeated"} {
		if _, err := b.Resize(t.Context(), "vm1", ResizeSpec{Storage: 20 * gib}); err != nil {
			t.Fatalf("%s Resize: %v", run, err)
		}
		if st, err := os.Stat(cow); err != nil || st.Size() != 20*gib {
			t.Fatalf("%s: cow stat %v, %v; want %d bytes", run, st, err, 20*gib)
		}
		if got := ext4Bytes(t, cow); got != 20*gib {
			t.Errorf("%s: filesystem spans %d bytes, want %d", run, got, 20*gib)
		}
	}
	if got := recordOf(t, b, "vm1").Config.Storage; got != 20*gib {
		t.Errorf("recorded storage %d, want %d", got, 20*gib)
	}

	if err := os.Truncate(cow, 40*gib); err != nil {
		t.Fatalf("grow the file past the record: %v", err)
	}
	if _, err := b.Resize(t.Context(), "vm1", ResizeSpec{Storage: 30 * gib}); err == nil || !strings.Contains(err.Error(), "is already") {
		t.Errorf("Resize under the file's size = %v, want a refusal that names its size", err)
	}
	if st, err := os.Stat(cow); err != nil || st.Size() != 40*gib {
		t.Errorf("cow stat %v, %v after the refusal; want it left at %d bytes", st, err, 40*gib)
	}
}

func TestGrowCOWRefusesASizeUnderTheDiskAsInvalid(t *testing.T) {
	cow := filepath.Join(t.TempDir(), types.COWRawFileName)
	if err := createSparseFile(cow, 2<<20); err != nil {
		t.Fatalf("create cow: %v", err)
	}
	if err := growCOW(t.Context(), nil, cow, 1<<20); !errors.Is(err, utils.ErrInvalid) || !strings.Contains(err.Error(), "is already 2097152 bytes") {
		t.Fatalf("growCOW = %v, want ErrInvalid that names the size", err)
	}
}

func TestGrowCOWGrowsAQcow2ByVirtualSize(t *testing.T) {
	requireTools(t, "qemu-img")
	const gib = int64(1) << 30
	overlay := filepath.Join(t.TempDir(), "overlay.qcow2")
	if err := utils.RunQemuImg(t.Context(), "create", "-f", "qcow2", overlay, "10G"); err != nil {
		t.Fatalf("create qcow2: %v", err)
	}
	for _, run := range []string{"first", "repeated"} {
		if err := growCOW(t.Context(), nil, overlay, 20*gib); err != nil {
			t.Fatalf("%s growCOW to 20G: %v", run, err)
		}
		hdr, ok, err := utils.ReadQcow2Header(overlay)
		if err != nil || !ok || hdr.VirtualSize != 20*gib {
			t.Errorf("%s growCOW to 20G: header %+v, %v, %v; want virtual size %d", run, hdr, ok, err, 20*gib)
		}
	}
	if err := growCOW(t.Context(), nil, overlay, 15*gib); err == nil || !strings.Contains(err.Error(), "is already") {
		t.Errorf("growCOW to 15G under a 20G disk: %v; want a refusal", err)
	}
}

func TestGrowCOWRunsResize2fsOnlyAfterACheckedFilesystem(t *testing.T) {
	tests := []struct {
		name, e2fsck string
		wantResize   bool
	}{
		{name: "clean", e2fsck: "exit 0", wantResize: true},
		{name: "repaired", e2fsck: "exit 1", wantResize: true},
		{name: "errors left", e2fsck: "exit 4"},
		{name: "killed by a signal", e2fsck: "kill -9 $$"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			bin := t.TempDir()
			ran := filepath.Join(bin, "resize2fs-ran")
			writeDiskTools(t, bin, tt.e2fsck, ": > "+ran)
			t.Setenv("PATH", bin)
			cow := filepath.Join(t.TempDir(), types.COWRawFileName)
			if err := createSparseFile(cow, 1<<20); err != nil {
				t.Fatalf("create cow: %v", err)
			}

			err := growCOW(t.Context(), nil, cow, 2<<20)

			if _, statErr := os.Stat(ran); (statErr == nil) != tt.wantResize || (err == nil) != tt.wantResize {
				t.Errorf("growCOW = %v, resize2fs ran = %v; want resize2fs to run = %v", err, statErr == nil, tt.wantResize)
			}
		})
	}
}

func TestResizeLandsTheRecordWhenCanceledAfterTheDiskGrew(t *testing.T) {
	const gib = int64(1) << 30
	bin := t.TempDir()
	started, gate := filepath.Join(bin, "started"), filepath.Join(bin, "gate")
	if err := syscall.Mkfifo(gate, 0o600); err != nil {
		t.Fatalf("mkfifo: %v", err)
	}
	writeDiskTools(t, bin, ": > "+started+"; read _ < "+gate, ":")
	t.Setenv("PATH", bin)
	b, _ := newMeteringTestBackend(t)
	seedRawCOW(t, b, "vm1", 10*gib)
	ctx, cancel := context.WithCancel(t.Context())
	go func() {
		for t.Context().Err() == nil {
			if _, err := os.Stat(started); err == nil {
				break
			}
			time.Sleep(time.Millisecond)
		}
		cancel()
		_ = os.WriteFile(gate, []byte("\n"), 0)
	}()

	if _, err := b.Resize(ctx, "vm1", ResizeSpec{Storage: 20 * gib}); err != nil {
		t.Fatalf("Resize canceled while e2fsck ran: %v", err)
	}

	if got := recordOf(t, b, "vm1").Config.Storage; got != 20*gib {
		t.Errorf("recorded storage %d after the disk grew to %d", got, 20*gib)
	}
}

func TestResizeKilledUnderADiskToolLeavesTheVMLockedUntilTheToolExits(t *testing.T) {
	for _, running := range []string{"e2fsck", "resize2fs"} {
		t.Run(running, func(t *testing.T) {
			bin, dir := t.TempDir(), t.TempDir()
			started, gate := filepath.Join(bin, "started"), filepath.Join(bin, "gate")
			if err := syscall.Mkfifo(gate, 0o600); err != nil {
				t.Fatalf("mkfifo: %v", err)
			}
			scripts := map[string]string{"e2fsck": ":", "resize2fs": ":"}
			scripts[running] = ": > " + started + "; read _ < " + gate
			writeDiskTools(t, bin, scripts["e2fsck"], scripts["resize2fs"])
			b, _ := meteringTestBackendAt(t, dir)
			seedRawCOW(t, b, "vm1", 10<<30)
			cli := contracttest.WorkerCmd("TestResizeWorker", "META_MP_DIR="+dir, "TMPDIR="+dir, "PATH="+bin)
			cli.Stdout, cli.Stderr = t.Output(), t.Output()
			if err := cli.Start(); err != nil {
				t.Fatalf("start the resize: %v", err)
			}
			waitForFile(t, started)
			if err := cli.Process.Kill(); err != nil {
				t.Fatalf("kill the resize: %v", err)
			}
			_ = cli.Wait()

			unlock, ok, err := b.TryLockVMOps(t.Context(), "vm1")
			if ok {
				unlock()
			}
			go os.WriteFile(gate, []byte("\n"), 0)
			if err != nil || ok {
				t.Fatalf("ops lock while %s runs: taken %v, %v; want it busy", running, ok, err)
			}
			ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
			defer cancel()
			if unlock, err = b.LockVMOps(ctx, "vm1"); err != nil {
				t.Fatalf("ops lock after %s exited: %v", running, err)
			}
			unlock()
		})
	}
}

func TestResizeWorker(t *testing.T) {
	dir, _ := contracttest.HelperEnv(t)
	b, _ := meteringTestBackendAt(t, dir)
	if _, err := b.Resize(t.Context(), "vm1", ResizeSpec{Storage: 20 << 30}); err != nil {
		t.Fatal(err)
	}
}

func TestResizeRefusesAVMWhoseDeleteHasBegun(t *testing.T) {
	b, ledger := newMeteringTestBackend(t)
	seedVMRecord(t, b, "vm1", 2, 4<<30, 20<<30, true)
	markDeleting(t, b, "vm1", leaseTombstone(t, b, recordOf(t, b, "vm1")))
	ledger.Reset()

	if _, err := b.Resize(t.Context(), "vm1", ResizeSpec{CPU: 4}); err == nil {
		t.Fatal("resized a VM that is being deleted")
	}
	for _, e := range ledger.Entries() {
		if e.Reason == metering.ReasonResize {
			t.Errorf("ledger has %+v for a VM that is being deleted", e)
		}
	}
}

func seedRawCOW(t *testing.T, b *Backend, id string, size int64) string {
	t.Helper()
	seedVMRecord(t, b, id, 2, 4<<30, size, true)
	cow := filepath.Join(recordOf(t, b, id).RunDir, types.COWRawFileName)
	if err := createSparseFile(cow, size); err != nil {
		t.Fatalf("create cow: %v", err)
	}
	if err := b.UpdateRecord(t.Context(), id, func(r *VMRecord) error {
		r.StorageConfigs = []*types.StorageConfig{{Path: cow, Serial: CowSerial, Role: types.StorageRoleCOW}}
		return nil
	}); err != nil {
		t.Fatalf("record the cow: %v", err)
	}
	return cow
}

func writeDiskTools(t *testing.T, bin, e2fsck, resize2fs string) {
	t.Helper()
	for tool, script := range map[string]string{"e2fsck": e2fsck, "resize2fs": resize2fs} {
		if err := os.WriteFile(filepath.Join(bin, tool), []byte("#!/bin/sh\n"+script+"\n"), 0o700); err != nil {
			t.Fatalf("write %s: %v", tool, err)
		}
	}
}

func waitForFile(t *testing.T, path string) {
	t.Helper()
	for deadline := time.Now().Add(10 * time.Second); time.Now().Before(deadline); time.Sleep(time.Millisecond) {
		if _, err := os.Stat(path); err == nil {
			return
		}
	}
	t.Fatalf("%s did not appear", path)
}

func requireTools(t *testing.T, names ...string) {
	t.Helper()
	for _, name := range names {
		if _, err := exec.LookPath(name); err != nil {
			t.Skipf("%s not installed", name)
		}
	}
}

func ext4Bytes(t *testing.T, path string) int64 {
	t.Helper()
	out, err := exec.CommandContext(t.Context(), "dumpe2fs", "-h", path).Output()
	if err != nil {
		t.Fatalf("dumpe2fs: %v", err)
	}
	var blocks, blockSize int64
	for line := range strings.SplitSeq(string(out), "\n") {
		if v, ok := strings.CutPrefix(line, "Block count:"); ok {
			blocks = mustParseInt(t, v)
		}
		if v, ok := strings.CutPrefix(line, "Block size:"); ok {
			blockSize = mustParseInt(t, v)
		}
	}
	return blocks * blockSize
}

func mustParseInt(t *testing.T, s string) int64 {
	t.Helper()
	n, err := types.ParseSize(strings.TrimSpace(s))
	if err != nil {
		t.Fatalf("parse %q: %v", s, err)
	}
	return n
}
