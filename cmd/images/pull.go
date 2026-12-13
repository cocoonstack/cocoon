package images

import (
	"cmp"
	"context"
	"fmt"
	"sync/atomic"

	"github.com/projecteru2/core/log"
	"github.com/spf13/cobra"

	"github.com/cocoonstack/cocoon/cmd/cliutil"
	cmdcore "github.com/cocoonstack/cocoon/cmd/core"
	imagebackend "github.com/cocoonstack/cocoon/images"
	"github.com/cocoonstack/cocoon/progress"
	"github.com/cocoonstack/cocoon/types"
)

func (h Handler) Pull(cmd *cobra.Command, args []string) error {
	ctx, conf := h.Init(cmd)
	logger := log.WithFunc("cmd.images.pull")
	ociStore, cloudimgStore, err := cmdcore.InitImageBackendsForPull(ctx, conf)
	if err != nil {
		return err
	}

	force := cliutil.FlagBool(cmd, "force")
	wantJSON := cliutil.WantJSON(cmd)

	pulled := make([]*types.Image, 0, len(args))
	finish := func(err error) error {
		if wantJSON {
			return cmp.Or(cliutil.OutputJSON(pulled), err)
		}
		return err
	}
	for _, image := range args {
		var store imagebackend.Images
		var tracker progress.Tracker
		endBar := func() {}
		if cliutil.IsURL(image) {
			store = cloudimgStore
			// The byte progress bar goes to stdout, so JSON output leaves it out.
			tracker, endBar = cloudimgPullTracker(ctx, logger, image, !wantJSON)
		} else {
			store, tracker = ociStore, ociTracker(ctx, logger, image, func(total int) string {
				return fmt.Sprintf("pulling OCI image %s (%d layers)", image, total)
			})
		}
		if err := store.Pull(ctx, image, force, tracker); err != nil {
			endBar()
			return finish(fmt.Errorf("pull %s: %w", image, err))
		}
		if !wantJSON {
			continue
		}
		img, inspectErr := store.Inspect(ctx, image)
		if inspectErr != nil {
			return finish(fmt.Errorf("inspect pulled image %s: %w", image, inspectErr))
		}
		if img == nil {
			return finish(fmt.Errorf("pulled image %s is not in the %s store", image, store.Type()))
		}
		pulled = append(pulled, img)
	}
	return finish(nil)
}

func cloudimgPullTracker(ctx context.Context, logger *log.Fields, url string, showProgress bool) (tracker progress.Tracker, endBar func()) {
	var barOpen atomic.Bool
	endBar = func() {
		if barOpen.Swap(false) {
			fmt.Println()
		}
	}
	return func(e progress.Event) {
		if e.Phase != progress.PhaseDownload {
			endBar()
		}
		switch e.Phase {
		case progress.PhaseDownload:
			switch {
			case e.BytesDone == 0 && e.BytesTotal > 0:
				logger.Infof(ctx, "downloading cloud image %s (%s)", url, cliutil.FormatSize(e.BytesTotal))
			case e.BytesDone == 0:
				logger.Infof(ctx, "downloading cloud image %s", url)
			case !showProgress:
			case e.BytesTotal > 0:
				pct := float64(e.BytesDone) / float64(e.BytesTotal) * 100
				fmt.Printf("\r  %s / %s (%.1f%%)", cliutil.FormatSize(e.BytesDone), cliutil.FormatSize(e.BytesTotal), pct)
				barOpen.Store(true)
			default:
				fmt.Printf("\r  %s downloaded", cliutil.FormatSize(e.BytesDone))
				barOpen.Store(true)
			}
		case progress.PhaseConvert:
			logger.Info(ctx, "converting to qcow2...")
		case progress.PhaseCommit:
			logger.Info(ctx, "committing...")
		case progress.PhaseDone:
			logger.Infof(ctx, "done: %s", url)
		}
	}, endBar
}
