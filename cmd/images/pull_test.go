package images

import (
	"strconv"
	"strings"
	"testing"

	"github.com/projecteru2/core/log"

	"github.com/cocoonstack/cocoon/cmd/cliutil/clitest"
	"github.com/cocoonstack/cocoon/progress"
)

func TestCloudimgPullTrackerDrawsTheBarOnlyWhenAsked(t *testing.T) {
	events := []progress.Event{
		{Phase: progress.PhaseDownload, BytesTotal: 100},
		{Phase: progress.PhaseDownload, BytesDone: 50, BytesTotal: 100},
		{Phase: progress.PhaseDownload, BytesDone: 70},
		{Phase: progress.PhaseConvert},
		{Phase: progress.PhaseDone},
	}
	for _, showProgress := range []bool{true, false} {
		t.Run(strconv.FormatBool(showProgress), func(t *testing.T) {
			got := clitest.CaptureStdout(t, func() {
				tracker, _ := cloudimgPullTracker(t.Context(), log.WithFunc("test"), "https://example.com/x.img", showProgress)
				for _, e := range events {
					tracker(e)
				}
			})
			if showProgress != strings.Contains(got, "\r") || (!showProgress && got != "") {
				t.Errorf("stdout = %q, want the bar only with showProgress", got)
			}
		})
	}
}

func TestCloudimgPullTrackerEndsAnOpenBarOnce(t *testing.T) {
	bar := progress.Event{Phase: progress.PhaseDownload, BytesDone: 50, BytesTotal: 100}
	tests := []struct {
		name   string
		events []progress.Event
		failed bool
		want   string
	}{
		{"converted", []progress.Event{bar, {Phase: progress.PhaseConvert}, {Phase: progress.PhaseCommit}, {Phase: progress.PhaseDone}}, false, "\r  50B / 100B (50.0%)\n"},
		{"already qcow2", []progress.Event{bar, {Phase: progress.PhaseCommit}, {Phase: progress.PhaseDone}}, false, "\r  50B / 100B (50.0%)\n"},
		{"size not known", []progress.Event{{Phase: progress.PhaseDownload, BytesDone: 70}, {Phase: progress.PhaseCommit}, {Phase: progress.PhaseDone}}, false, "\r  70B downloaded\n"},
		{"no bar drawn", []progress.Event{{Phase: progress.PhaseConvert}, {Phase: progress.PhaseCommit}, {Phase: progress.PhaseDone}}, false, ""},
		{"failed download", []progress.Event{bar}, true, "\r  50B / 100B (50.0%)\n"},
		{"failed after the bar ended", []progress.Event{bar, {Phase: progress.PhaseCommit}}, true, "\r  50B / 100B (50.0%)\n"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := clitest.CaptureStdout(t, func() {
				tracker, endBar := cloudimgPullTracker(t.Context(), log.WithFunc("test"), "https://example.com/x.img", true)
				for _, e := range tt.events {
					tracker(e)
				}
				if tt.failed {
					endBar()
				}
			})
			if got != tt.want {
				t.Errorf("stdout = %q, want %q", got, tt.want)
			}
		})
	}
}
