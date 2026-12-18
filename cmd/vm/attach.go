package vm

import (
	"github.com/projecteru2/core/log"
	"github.com/spf13/cobra"

	"github.com/cocoonstack/cocoon/api"
	"github.com/cocoonstack/cocoon/cmd/cliutil"
	"github.com/cocoonstack/cocoon/extend/fs"
	"github.com/cocoonstack/cocoon/extend/vfio"
)

func (h Handler) FsAttach(cmd *cobra.Command, args []string) error {
	ctx, conf := h.Init(cmd)
	socket := cliutil.FlagStr(cmd, "socket")
	tag := cliutil.FlagStr(cmd, "tag")
	numQ := cliutil.FlagInt(cmd, "num-queues")
	qSize := cliutil.FlagInt(cmd, "queue-size")
	res, err := api.AttachFS(ctx, conf, args[0], fs.Spec{Socket: socket, Tag: tag, NumQueues: numQ, QueueSize: qSize})
	return outputOrLog(cmd, res, err, func() {
		log.WithFunc("cmd.vm.fs.attach").Infof(ctx, "attached fs tag=%s id=%s vm=%s", tag, res.ID, args[0])
	})
}

func (h Handler) FsDetach(cmd *cobra.Command, args []string) error {
	ctx, conf := h.Init(cmd)
	tag := cliutil.FlagStr(cmd, "tag")
	res, err := api.DetachFS(ctx, conf, args[0], tag)
	return outputOrLog(cmd, res, err, func() {
		log.WithFunc("cmd.vm.fs.detach").Infof(ctx, "detached fs tag=%s vm=%s", tag, args[0])
	})
}

func (h Handler) DeviceAttach(cmd *cobra.Command, args []string) error {
	ctx, conf := h.Init(cmd)
	pci := cliutil.FlagStr(cmd, "pci")
	id := cliutil.FlagStr(cmd, "id")
	res, err := api.AttachDevice(ctx, conf, args[0], vfio.Spec{PCI: pci, ID: id})
	return outputOrLog(cmd, res, err, func() {
		log.WithFunc("cmd.vm.device.attach").Infof(ctx, "attached device pci=%s id=%s vm=%s", pci, res.ID, args[0])
	})
}

func (h Handler) DeviceDetach(cmd *cobra.Command, args []string) error {
	ctx, conf := h.Init(cmd)
	id := cliutil.FlagStr(cmd, "id")
	res, err := api.DetachDevice(ctx, conf, args[0], id)
	return outputOrLog(cmd, res, err, func() {
		log.WithFunc("cmd.vm.device.detach").Infof(ctx, "detached device id=%s vm=%s", id, args[0])
	})
}
