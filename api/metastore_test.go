package api

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/cocoonstack/cocoon/config"
	"github.com/cocoonstack/cocoon/hypervisor"
	"github.com/cocoonstack/cocoon/lock/flock"
	"github.com/cocoonstack/cocoon/meta"
	metasqlite "github.com/cocoonstack/cocoon/meta/sqlite"
	"github.com/cocoonstack/cocoon/utils"
)

func TestMetaStoreOpenErrorThenCloseNoPanic(t *testing.T) {
	conf := testConf(t)
	conf.MetaBackend = "sqlite"
	writeLegacyJSON(t, conf)
	if _, err := MetaStore(conf); err == nil {
		t.Fatal("want open error on explicit sqlite over an uninitialized legacy root")
	}
	CloseMetaStore(t.Context())
	resetMetaStore()
}

func TestMetaStoreBootstrapsFreshRoot(t *testing.T) {
	conf := testConf(t)
	s, err := MetaStore(conf)
	if err != nil {
		t.Fatalf("bootstrap fresh root: %v", err)
	}
	if s == nil {
		t.Fatal("nil store")
	}
	if !utils.FileExists(MetaDBPath(conf)) {
		t.Fatal("meta.db not created")
	}
}

func TestMetaStoreJSONFreshRootLocksPeerNamespace(t *testing.T) {
	conf := testConf(t)
	conf.MetaBackend = config.MetaBackendJSON
	s, err := MetaStore(conf)
	if err != nil {
		t.Fatalf("open fresh json root: %v", err)
	}
	ch := hypervisor.VMNamespaceName(string(config.HypervisorCloudHypervisor))
	fc := hypervisor.VMNamespaceName(string(config.HypervisorFirecracker))
	if err := s.Update(t.Context(), meta.Scope{Write: ch, Read: []string{fc}}, meta.CommitDurable, func(meta.Writer) error { return nil }); err != nil {
		t.Fatalf("placement-shaped update on a fresh json root: %v", err)
	}
}

func TestMetaStoreKeepsLegacyJSON(t *testing.T) {
	conf := testConf(t)
	writeLegacyJSON(t, conf)
	s, err := MetaStore(conf)
	if err != nil {
		t.Fatalf("open legacy root: %v", err)
	}
	if s == nil {
		t.Fatal("nil store")
	}
	if utils.FileExists(MetaDBPath(conf)) {
		t.Fatal("legacy root must not grow a sqlite store")
	}
}

func TestMetaStoreRepairsCrashedBootstrap(t *testing.T) {
	conf := testConf(t)
	writeFile(t, MetaDBPath(conf), "")
	s, err := MetaStore(conf)
	if err != nil {
		t.Fatalf("repair crashed bootstrap: %v", err)
	}
	if s == nil {
		t.Fatal("nil store")
	}
}

func TestMetaStoreRefusesJSONOverSQLiteData(t *testing.T) {
	conf := testConf(t)
	if _, err := MetaStore(conf); err != nil {
		t.Fatalf("bootstrap sqlite root: %v", err)
	}
	CloseMetaStore(t.Context())
	resetMetaStore()
	conf.MetaBackend = config.MetaBackendJSON
	if _, err := MetaStore(conf); err == nil {
		t.Fatal("json backend opened over a live meta.db and would hide its records")
	}
}

func TestMetaStoreHoldsTheStoreLeaseUntilClosed(t *testing.T) {
	conf := testConf(t)
	if _, err := MetaStore(conf); err != nil {
		t.Fatalf("open: %v", err)
	}
	exclusive := flock.New(filepath.Join(filepath.Dir(MetaDBPath(conf)), metasqlite.StoreLockName))
	if ok, err := exclusive.TryLock(t.Context()); err != nil || ok {
		t.Fatalf("exclusive lock beside an open store: ok=%v err=%v, want refused", ok, err)
	}
	CloseMetaStore(t.Context())
	if ok, err := exclusive.TryLock(t.Context()); err != nil || !ok {
		t.Fatalf("exclusive lock after close: ok=%v err=%v", ok, err)
	}
	if err := exclusive.Unlock(t.Context()); err != nil {
		t.Fatal(err)
	}
}

func TestMetaStoreBlamesConvertOnlyForATimeout(t *testing.T) {
	conf := testConf(t)
	if err := os.MkdirAll(filepath.Join(filepath.Dir(MetaDBPath(conf)), metasqlite.StoreLockName), 0o750); err != nil {
		t.Fatalf("block the store lock path: %v", err)
	}
	_, err := MetaStore(conf)
	if err == nil || strings.Contains(err.Error(), "meta convert") {
		t.Fatalf("MetaStore = %v, want the lock open failure itself", err)
	}
}

func TestResolveMetaBackend(t *testing.T) {
	conf := testConf(t)
	if b := ResolveMetaBackend(conf); b != "sqlite" {
		t.Fatalf("fresh root: want sqlite, got %q", b)
	}
	writeLegacyJSON(t, conf)
	if b := ResolveMetaBackend(conf); b != "json" {
		t.Fatalf("legacy root: want json, got %q", b)
	}
	writeFile(t, MetaDBPath(conf), "x")
	if b := ResolveMetaBackend(conf); b != "sqlite" {
		t.Fatalf("meta.db present: want sqlite, got %q", b)
	}
	conf.MetaBackend = "json"
	if b := ResolveMetaBackend(conf); b != "json" {
		t.Fatalf("explicit setting must win, got %q", b)
	}
}

func writeLegacyJSON(t *testing.T, conf *config.Config) {
	writeFile(t, MetaJSONNamespaces(conf)[0].FilePath, `{"vms":{},"names":{}}`)
}
