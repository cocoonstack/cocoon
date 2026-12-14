package images

import (
	"fmt"
	"text/tabwriter"
	"time"

	"github.com/projecteru2/core/log"
	"github.com/spf13/cobra"

	"github.com/cocoonstack/cocoon/api"
	"github.com/cocoonstack/cocoon/cmd/cliutil"
)

func (h Handler) List(cmd *cobra.Command, _ []string) error {
	format, err := cliutil.Format(cmd)
	if err != nil {
		return err
	}
	ctx, conf := h.Init(cmd)
	all, err := api.ListImages(ctx, conf)
	if err != nil {
		return err
	}
	if len(all) == 0 && format != cliutil.FormatJSON {
		fmt.Println("No images found.")
		return nil
	}

	return cliutil.OutputFormatted(cmd, all, func(w *tabwriter.Writer) {
		fmt.Fprintln(w, "TYPE\tNAME\tDIGEST\tSIZE\tCREATED") //nolint:errcheck
		for _, img := range all {
			digest := img.ID[:min(len(img.ID), digestDisplayLen)]
			fmt.Fprintf(w, "%s\t%s\t%s\t%s\t%s\n", //nolint:errcheck
				img.Type, img.Name, digest,
				cliutil.FormatSize(img.Size),
				img.CreatedAt.Local().Format(time.DateTime))
		}
	})
}

func (h Handler) RM(cmd *cobra.Command, args []string) error {
	ctx, conf := h.Init(cmd)
	logger := log.WithFunc("cmd.images.rm")
	deleted, err := api.DeleteImages(ctx, conf, args)
	for _, ref := range deleted {
		logger.Infof(ctx, "deleted: %s", ref)
	}
	if err != nil {
		return err
	}
	if len(deleted) == 0 {
		logger.Info(ctx, "no matching images found")
	}
	return nil
}

func (h Handler) Inspect(cmd *cobra.Command, args []string) error {
	ctx, conf := h.Init(cmd)
	img, err := api.InspectImage(ctx, conf, args[0])
	if err != nil {
		return err
	}
	return cliutil.OutputJSON(img)
}
