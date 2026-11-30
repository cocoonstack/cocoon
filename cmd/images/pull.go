package images

import (
	"context"
	"fmt"

	"github.com/projecteru2/core/log"
	"github.com/spf13/cobra"

	"github.com/cocoonstack/cocoon/cmd/cliutil"
	cmdcore "github.com/cocoonstack/cocoon/cmd/core"
	imagebackend "github.com/cocoonstack/cocoon/images"
	"github.com/cocoonstack/cocoon/progress"
)

func (h Handler) Pull(cmd *cobra.Command, args []string) error {
	ctx, conf := h.Init(cmd)
	logger := log.WithFunc("cmd.images.pull")
	ociStore, cloudimgStore, err := cmdcore.InitImageBackendsForPull(ctx, conf)
	if err != nil {
		return err
	}

	force := cliutil.FlagBool(cmd, "force")

	for _, image := range args {
		var store imagebackend.Images
		var tracker progress.Tracker
		if cliutil.IsURL(image) {
			store, tracker = cloudimgStore, cloudimgPullTracker(ctx, logger, image)
		} else {
			store, tracker = ociStore, ociTracker(ctx, logger, image, func(total int) string {
				return fmt.Sprintf("pulling OCI image %s (%d layers)", image, total)
			})
		}
		if err := store.Pull(ctx, image, force, tracker); err != nil {
			return fmt.Errorf("pull %s: %w", image, err)
		}
	}
	return nil
}

func cloudimgPullTracker(ctx context.Context, logger *log.Fields, url string) progress.Tracker {
	return func(e progress.Event) {
		switch e.Phase {
		case progress.PhaseDownload:
			switch {
			case e.BytesDone == 0 && e.BytesTotal > 0:
				logger.Infof(ctx, "downloading cloud image %s (%s)", url, cliutil.FormatSize(e.BytesTotal))
			case e.BytesDone == 0:
				logger.Infof(ctx, "downloading cloud image %s", url)
			case e.BytesTotal > 0:
				pct := float64(e.BytesDone) / float64(e.BytesTotal) * 100
				fmt.Printf("\r  %s / %s (%.1f%%)", cliutil.FormatSize(e.BytesDone), cliutil.FormatSize(e.BytesTotal), pct)
			default:
				fmt.Printf("\r  %s downloaded", cliutil.FormatSize(e.BytesDone))
			}
		case progress.PhaseConvert:
			fmt.Println()
			logger.Info(ctx, "converting to qcow2...")
		case progress.PhaseCommit:
			logger.Info(ctx, "committing...")
		case progress.PhaseDone:
			logger.Infof(ctx, "done: %s", url)
		}
	}
}
