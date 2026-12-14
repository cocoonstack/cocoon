package meta

import (
	"cmp"
	"fmt"
	"path/filepath"

	"github.com/spf13/cobra"

	"github.com/cocoonstack/cocoon/api"
	"github.com/cocoonstack/cocoon/cmd/cliutil"
	"github.com/cocoonstack/cocoon/cmd/meta/convert"
	"github.com/cocoonstack/cocoon/config"
	"github.com/cocoonstack/cocoon/daemon"
	metasqlite "github.com/cocoonstack/cocoon/meta/sqlite"
)

type Handler struct {
	cliutil.BaseHandler
}

func (h Handler) InitStore(cmd *cobra.Command, _ []string) error {
	ctx, conf := h.Init(cmd)
	if b := api.ResolveMetaBackend(conf); b != config.MetaBackendSQLite {
		return fmt.Errorf("meta init applies to the sqlite backend; effective meta_backend is %q", b)
	}
	if api.LegacyJSONPresent(conf) {
		return fmt.Errorf("legacy json metadata present; a fresh sqlite store would shadow it — run `cocoon meta convert`")
	}
	dbPath := api.MetaDBPath(conf)
	if err := metasqlite.Init(ctx, dbPath, api.MetaNamespaces()...); err != nil {
		return err
	}
	fmt.Printf("initialized %s\n", dbPath)
	return nil
}

func (h Handler) Convert(cmd *cobra.Command, _ []string) error {
	ctx, conf := h.Init(cmd)
	// The source is always the other engine.
	target := cmp.Or(conf.MetaBackend, config.MetaBackendSQLite)
	dbPath := api.MetaDBPath(conf)
	spec := convert.Spec{
		MetaRoot:   filepath.Dir(dbPath),
		DBPath:     dbPath,
		DaemonLock: daemon.LockPath(conf.RootDir),
		Decls:      api.MetaNamespaces(),
		JSON:       api.MetaJSONNamespaces(conf),
	}
	if err := convert.Run(ctx, spec, target); err != nil {
		return err
	}
	fmt.Printf("meta store converted to %s\n", target)
	return nil
}

func (h Handler) Backup(cmd *cobra.Command, args []string) error {
	ctx, conf := h.Init(cmd)
	if b := api.ResolveMetaBackend(conf); b != config.MetaBackendSQLite {
		return fmt.Errorf("meta backup applies to the sqlite backend; effective meta_backend is %q", b)
	}
	if err := metasqlite.Backup(ctx, api.MetaDBPath(conf), args[0]); err != nil {
		return err
	}
	fmt.Printf("backed up to %s\n", args[0])
	return nil
}
