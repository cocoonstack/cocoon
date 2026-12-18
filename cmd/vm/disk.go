package vm

import (
	"github.com/projecteru2/core/log"
	"github.com/spf13/cobra"

	"github.com/cocoonstack/cocoon/api"
	"github.com/cocoonstack/cocoon/cmd/cliutil"
	"github.com/cocoonstack/cocoon/extend/disk"
	"github.com/cocoonstack/cocoon/types"
)

func (h Handler) DiskAttach(cmd *cobra.Command, args []string) error {
	fromSnapshot := cliutil.FlagStr(cmd, "from-snapshot")
	fromDir := cliutil.FlagStr(cmd, "from-dir")
	if fromSnapshot != "" || fromDir != "" {
		return h.diskAttachSnapshot(cmd, args, fromSnapshot, fromDir)
	}
	ctx, conf := h.Init(cmd)
	path := cliutil.FlagStr(cmd, "path")
	name := cliutil.FlagStr(cmd, "name")
	readonly := cliutil.FlagBool(cmd, "readonly")
	dioVal := cliutil.FlagStr(cmd, "directio")
	directIO, err := types.ParseDirectIO(dioVal)
	if err != nil {
		return err
	}
	res, err := api.AttachDisk(ctx, conf, args[0], disk.Spec{Path: path, Name: name, ReadOnly: readonly, DirectIO: directIO})
	return outputOrLog(cmd, res, err, func() {
		log.WithFunc("cmd.vm.disk.attach").Infof(ctx, "attached disk name=%s id=%s vm=%s", name, res.ID, args[0])
		printGuestHints(res.Hints)
	})
}

func (h Handler) DiskDetach(cmd *cobra.Command, args []string) error {
	ctx, conf := h.Init(cmd)
	name := cliutil.FlagStr(cmd, "name")
	res, err := api.DetachDisk(ctx, conf, args[0], name)
	return outputOrLog(cmd, res, err, func() {
		log.WithFunc("cmd.vm.disk.detach").Infof(ctx, "detached disk name=%s vm=%s", name, args[0])
		printGuestHints(res.Hints)
	})
}

func (h Handler) diskAttachSnapshot(cmd *cobra.Command, args []string, fromSnapshot, fromDir string) error {
	ctx, conf := h.Init(cmd)
	res, err := api.AttachSnapshotDisk(ctx, conf, args[0], fromSnapshot, fromDir)
	return outputOrLog(cmd, res, err, func() {
		log.WithFunc("cmd.vm.disk.attach").Infof(ctx, "attached snapshot disk name=%s id=%s format=%s vm=%s", res.Name, res.ID, res.Format, args[0])
	})
}
