package api

import (
	"context"
	"os"
	"path/filepath"
	"sync"
	"testing"

	"github.com/cocoonstack/cocoon/config"
	"github.com/cocoonstack/cocoon/hypervisor"
	"github.com/cocoonstack/cocoon/types"
	"github.com/cocoonstack/cocoon/utils"
)

type recordUpdater interface {
	UpdateRecord(context.Context, string, hypervisor.RecordHook) error
}

func testConf(t *testing.T) *config.Config {
	resetMetaStore()
	dir := t.TempDir()
	t.Cleanup(func() {
		CloseMetaStore(t.Context())
		resetMetaStore()
	})
	return &config.Config{RootDir: dir, RunDir: filepath.Join(dir, "run"), LogDir: filepath.Join(dir, "log")}
}

func resetMetaStore() {
	metaOnce = sync.Once{}
	metaStore = nil
	metaLease = nil
	metaErr = nil
}

func writeFile(t *testing.T, path, content string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o750); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
}

// reserveVM records a Cloud Hypervisor VM in Creating, then applies change to the record.
func reserveVM(t *testing.T, conf *config.Config, change func(*hypervisor.VMRecord)) string {
	t.Helper()
	return reserveVMOn(t, conf, config.HypervisorCloudHypervisor, change)
}

func reserveVMOn(t *testing.T, conf *config.Config, backend config.HypervisorType, change func(*hypervisor.VMRecord)) string {
	t.Helper()
	hyper, err := initHypervisor(t.Context(), conf, backend)
	if err != nil {
		t.Fatalf("init hypervisor: %v", err)
	}
	id := utils.GenerateID()
	if err := hyper.PrereserveVM(t.Context(), id, &types.VMConfig{Name: "vm-" + id[:8]}, nil); err != nil {
		t.Fatalf("reserve: %v", err)
	}
	if err := hyper.(recordUpdater).UpdateRecord(t.Context(), id, func(r *hypervisor.VMRecord) error {
		change(r)
		return nil
	}); err != nil {
		t.Fatalf("update record: %v", err)
	}
	return id
}

func shortSockPath(t *testing.T, name string) string {
	t.Helper()
	dir, err := os.MkdirTemp("/tmp", "cocoon-")
	if err != nil {
		t.Fatalf("temp dir: %v", err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(dir) })
	return filepath.Join(dir, name)
}
