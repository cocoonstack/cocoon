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
	id, err := api.AttachFS(ctx, conf, args[0], fs.Spec{Socket: socket, Tag: tag, NumQueues: numQ, QueueSize: qSize})
	if err != nil {
		return err
	}
	return outputOrLog(cmd, map[string]string{"vm": args[0], "tag": tag, "id": id}, func() {
		log.WithFunc("cmd.vm.fs.attach").Infof(ctx, "attached fs tag=%s id=%s vm=%s", tag, id, args[0])
	})
}

func (h Handler) FsDetach(cmd *cobra.Command, args []string) error {
	ctx, conf := h.Init(cmd)
	tag := cliutil.FlagStr(cmd, "tag")
	if err := api.DetachFS(ctx, conf, args[0], tag); err != nil {
		return err
	}
	return outputOrLog(cmd, map[string]string{"vm": args[0], "tag": tag}, func() {
		log.WithFunc("cmd.vm.fs.detach").Infof(ctx, "detached fs tag=%s vm=%s", tag, args[0])
	})
}

func (h Handler) DeviceAttach(cmd *cobra.Command, args []string) error {
	ctx, conf := h.Init(cmd)
	pci := cliutil.FlagStr(cmd, "pci")
	id := cliutil.FlagStr(cmd, "id")
	deviceID, err := api.AttachDevice(ctx, conf, args[0], vfio.Spec{PCI: pci, ID: id})
	if err != nil {
		return err
	}
	return outputOrLog(cmd, map[string]string{"vm": args[0], "pci": pci, "id": deviceID}, func() {
		log.WithFunc("cmd.vm.device.attach").Infof(ctx, "attached device pci=%s id=%s vm=%s", pci, deviceID, args[0])
	})
}

func (h Handler) DeviceDetach(cmd *cobra.Command, args []string) error {
	ctx, conf := h.Init(cmd)
	id := cliutil.FlagStr(cmd, "id")
	if err := api.DetachDevice(ctx, conf, args[0], id); err != nil {
		return err
	}
	return outputOrLog(cmd, map[string]string{"vm": args[0], "id": id}, func() {
		log.WithFunc("cmd.vm.device.detach").Infof(ctx, "detached device id=%s vm=%s", id, args[0])
	})
}
