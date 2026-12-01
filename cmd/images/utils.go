package images

import (
	"context"

	"github.com/projecteru2/core/log"

	"github.com/cocoonstack/cocoon/progress"
)

type pullMsgFunc func(total int) string

func ociTracker(ctx context.Context, logger *log.Fields, name string, pullMsg pullMsgFunc) progress.Tracker {
	return func(e progress.Event) {
		switch e.Phase {
		case progress.PhasePull:
			logger.Info(ctx, pullMsg(e.Total))
		case progress.PhaseLayer:
			logger.Infof(ctx, "[%d/%d] %s done", e.Index+1, e.Total, e.Digest)
		case progress.PhaseCommit:
			logger.Info(ctx, "committing...")
		case progress.PhaseDone:
			logger.Infof(ctx, "done: %s", name)
		}
	}
}

// Imports have no byte progress; cloudimgPullTracker keeps its own progress-bar tracker.
func cloudimgImportTracker(ctx context.Context, logger *log.Fields, name, downloadMsg string) progress.Tracker {
	return func(e progress.Event) {
		switch e.Phase {
		case progress.PhaseDownload:
			logger.Info(ctx, downloadMsg)
		case progress.PhaseConvert:
			logger.Info(ctx, "converting to qcow2...")
		case progress.PhaseCommit:
			logger.Info(ctx, "committing...")
		case progress.PhaseDone:
			logger.Infof(ctx, "done: %s", name)
		}
	}
}
