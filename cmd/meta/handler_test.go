package meta

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/cocoonstack/cocoon/api"
	"github.com/cocoonstack/cocoon/cmd/meta/convert"
	"github.com/cocoonstack/cocoon/config"
	"github.com/cocoonstack/cocoon/utils"
)

func TestConvertRefusesWhileMetaStoreOpen(t *testing.T) {
	dir := t.TempDir()
	conf := &config.Config{RootDir: dir, RunDir: filepath.Join(dir, "run"), LogDir: filepath.Join(dir, "log")}
	legacy := api.MetaJSONNamespaces(conf)[0].FilePath
	if err := os.MkdirAll(filepath.Dir(legacy), 0o750); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(legacy, []byte(`{"vms":{},"names":{}}`), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := api.MetaStore(conf); err != nil {
		t.Fatalf("open legacy root: %v", err)
	}
	t.Cleanup(func() { api.CloseMetaStore(t.Context()) })
	dbPath := api.MetaDBPath(conf)
	spec := convert.Spec{
		MetaRoot:   filepath.Dir(dbPath),
		DBPath:     dbPath,
		DaemonLock: filepath.Join(conf.RootDir, "locks", "daemon.lock"),
		Decls:      api.MetaNamespaces(),
		JSON:       api.MetaJSONNamespaces(conf),
	}
	err := convert.Run(t.Context(), spec, config.MetaBackendSQLite)
	if err == nil || !strings.Contains(err.Error(), "hold the meta store") {
		t.Fatalf("want refusal while a store handle is open, got %v", err)
	}
	if !utils.FileExists(legacy) || utils.FileExists(dbPath) {
		t.Fatal("the refused convert touched the stores")
	}
	api.CloseMetaStore(t.Context())
	if err := convert.Run(t.Context(), spec, config.MetaBackendSQLite); err != nil {
		t.Fatalf("convert after the store closed: %v", err)
	}
}
