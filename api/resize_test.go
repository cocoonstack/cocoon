package api

import (
	"errors"
	"os"
	"path/filepath"
	"slices"
	"testing"

	"github.com/cocoonstack/cocoon/config"
	"github.com/cocoonstack/cocoon/hypervisor"
	"github.com/cocoonstack/cocoon/types"
	"github.com/cocoonstack/cocoon/utils"
)

func TestResizeRefusesASpecThatChangesNothing(t *testing.T) {
	_, _, err := ResizeVM(t.Context(), &config.Config{}, "vm", hypervisor.ResizeSpec{})
	if want := "vm resize: one of cpu, memory and storage is required"; !errors.Is(err, utils.ErrInvalid) || err.Error() != want {
		t.Fatalf("ResizeVM = %v, want ErrInvalid with %q", err, want)
	}
}

func TestResizeReturnsTheRecordBeforeAndTheGuestStepsAfter(t *testing.T) {
	conf := testConf(t)
	dir := t.TempDir()
	for _, tool := range []string{"e2fsck", "resize2fs"} {
		if err := os.WriteFile(filepath.Join(dir, tool), []byte("#!/bin/sh\n"), 0o700); err != nil {
			t.Fatal(err)
		}
	}
	t.Setenv("PATH", dir)
	cow := filepath.Join(dir, types.COWRawFileName)
	writeFile(t, cow, "")
	id := reserveVM(t, conf, func(r *hypervisor.VMRecord) {
		r.State = types.VMStateStopped
		r.Config.CPU, r.Config.Memory, r.Config.Storage, r.Config.ImageType = 1, 1<<30, 10<<30, types.ImageTypeCloudImg
		r.StorageConfigs = []*types.StorageConfig{{Path: cow, Serial: hypervisor.CowSerial, Role: types.StorageRoleCOW}}
	})
	before, after, err := ResizeVM(t.Context(), conf, id, hypervisor.ResizeSpec{Storage: 20 << 30})
	if err != nil {
		t.Fatal(err)
	}
	if before.Config.Storage != 10<<30 || after.Config.Storage != 20<<30 || !slices.Equal(after.Hints, []string{cloudimgGrowHint}) {
		t.Fatalf("ResizeVM = %d bytes before, %d after, hints %q; want 10 GiB, 20 GiB and the grow hint", before.Config.Storage, after.Config.Storage, after.Hints)
	}
}
