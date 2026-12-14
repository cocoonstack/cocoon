package vm

import (
	"github.com/projecteru2/core/log"
	"github.com/spf13/cobra"

	"github.com/cocoonstack/cocoon/cmd/cliutil"
	cmdcore "github.com/cocoonstack/cocoon/cmd/core"
	"github.com/cocoonstack/cocoon/extend/disk"
	"github.com/cocoonstack/cocoon/types"
)

type diskResult struct {
	VM     string   `json:"vm"`
	Name   string   `json:"name"`
	ID     string   `json:"id,omitempty"`
	Format string   `json:"format,omitempty"`
	Hints  []string `json:"hints,omitempty"`
}

func (h Handler) DiskAttach(cmd *cobra.Command, args []string) error {
	fromSnapshot := cliutil.FlagStr(cmd, "from-snapshot")
	fromDir := cliutil.FlagStr(cmd, "from-dir")
	if fromSnapshot != "" || fromDir != "" {
		return h.diskAttachSnapshot(cmd, args, fromSnapshot, fromDir)
	}
	ctx, hyper, a, err := h.resolveAttacher[disk.Attacher](cmd, args, "disk attach", disk.ErrUnsupportedBackend)
	if err != nil {
		return err
	}
	path := cliutil.FlagStr(cmd, "path")
	name := cliutil.FlagStr(cmd, "name")
	readonly := cliutil.FlagBool(cmd, "readonly")
	dioVal := cliutil.FlagStr(cmd, "directio")
	directIO, err := types.ParseDirectIO(dioVal)
	if err != nil {
		return err
	}
	id, err := a.DiskAttach(ctx, args[0], disk.Spec{Path: path, Name: name, ReadOnly: readonly, DirectIO: directIO})
	if err != nil {
		return err
	}
	out := diskResult{VM: args[0], Name: name, ID: id}
	if cmdcore.IsFirecracker(hyper.Type()) {
		out.Hints = []string{cmdcore.PCIRescanHint}
	}
	return outputOrLog(cmd, out, func() {
		log.WithFunc("cmd.vm.disk.attach").Infof(ctx, "attached disk name=%s id=%s vm=%s", name, id, args[0])
		printGuestHints(out.Hints)
	})
}

func (h Handler) DiskDetach(cmd *cobra.Command, args []string) error {
	ctx, hyper, a, err := h.resolveAttacher[disk.Attacher](cmd, args, "disk detach", disk.ErrUnsupportedBackend)
	if err != nil {
		return err
	}
	name := cliutil.FlagStr(cmd, "name")
	if err := a.DiskDetach(ctx, args[0], name); err != nil {
		return err
	}
	out := diskResult{VM: args[0], Name: name}
	if cmdcore.IsFirecracker(hyper.Type()) {
		out.Hints = []string{pciDiskRemoveHint}
	}
	return outputOrLog(cmd, out, func() {
		log.WithFunc("cmd.vm.disk.detach").Infof(ctx, "detached disk name=%s vm=%s", name, args[0])
		printGuestHints(out.Hints)
	})
}

func (h Handler) diskAttachSnapshot(cmd *cobra.Command, args []string, fromSnapshot, fromDir string) error {
	ctx, conf := h.Init(cmd)
	name, id, format, err := cmdcore.AttachSnapshotDisk(ctx, conf, args[0], fromSnapshot, fromDir)
	if err != nil {
		return err
	}
	return outputOrLog(cmd, diskResult{VM: args[0], Name: name, ID: id, Format: format}, func() {
		log.WithFunc("cmd.vm.disk.attach").Infof(ctx, "attached snapshot disk name=%s id=%s format=%s vm=%s", name, id, format, args[0])
	})
}
