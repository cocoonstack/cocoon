package images

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/projecteru2/core/log"

	"github.com/cocoonstack/cocoon/cmd/cliutil"
	"github.com/cocoonstack/cocoon/cmd/cliutil/clitest"
	"github.com/cocoonstack/cocoon/config"
	"github.com/cocoonstack/cocoon/progress"
	"github.com/cocoonstack/cocoon/utils"
)

func TestListPrintsAnEmptyJSONArrayForAnEmptyStore(t *testing.T) {
	dir := t.TempDir()
	conf := &config.Config{RootDir: dir, RunDir: filepath.Join(dir, "run"), LogDir: filepath.Join(dir, "log")}
	h := Handler{ConfProvider: func() *config.Config { return conf }}
	for _, tt := range []struct {
		format string
		want   string
	}{
		{cliutil.FormatJSON, "[]\n"},
		{cliutil.FormatTable, "No images found.\n"},
	} {
		list, _, err := Command(h).Find([]string{"list"})
		if err != nil {
			t.Fatalf("find list: %v", err)
		}
		if err := list.Flags().Set("format", tt.format); err != nil {
			t.Fatalf("set format: %v", err)
		}
		var runErr error
		got := clitest.CaptureStdout(t, func() { runErr = h.List(list, nil) })
		if runErr != nil {
			t.Fatalf("List --format %s: %v", tt.format, runErr)
		}
		if got != tt.want {
			t.Errorf("List --format %s printed %q, want %q", tt.format, got, tt.want)
		}
	}
}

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

func TestDetectReader(t *testing.T) {
	qcow2Data := slices.Concat(utils.Qcow2Magic, make([]byte, 100))
	tarData := []byte("this is a tar-like stream of data, not really tar but not qcow2 either")
	patterned := make([]byte, 16384)
	for i := range patterned {
		patterned[i] = byte(i % 251)
	}

	tests := []struct {
		name     string
		input    []byte
		wantType importSourceKind
		wantData []byte
	}{
		{
			name:     "raw qcow2",
			input:    qcow2Data,
			wantType: importSourceQcow2,
			wantData: qcow2Data,
		},
		{
			name:     "gzip qcow2",
			input:    gzipWrap(t, qcow2Data),
			wantType: importSourceQcow2,
			wantData: qcow2Data,
		},
		{
			name:     "raw tar",
			input:    tarData,
			wantType: importSourceTar,
			wantData: tarData,
		},
		{
			name:     "gzip tar",
			input:    gzipWrap(t, tarData),
			wantType: importSourceTar,
			wantData: tarData,
		},
		{
			name:     "gzip tar larger than the sniff window",
			input:    gzipWrap(t, patterned),
			wantType: importSourceTar,
			wantData: patterned,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			r, typ, cleanup, err := detectReader(bytes.NewReader(tt.input))
			if err != nil {
				t.Fatalf("detectReader: %v", err)
			}
			defer cleanup()

			if typ != tt.wantType {
				t.Errorf("type: got %d, want %d", typ, tt.wantType)
			}

			got, err := io.ReadAll(r)
			if err != nil {
				t.Fatalf("ReadAll: %v", err)
			}
			if !bytes.Equal(got, tt.wantData) {
				t.Errorf("data mismatch: got %d bytes, want %d", len(got), len(tt.wantData))
			}
		})
	}
}

func TestDetectReader_TooShort(t *testing.T) {
	_, _, _, err := detectReader(bytes.NewReader([]byte{0x00}))
	if err == nil {
		t.Fatal("expected error for 1-byte input")
	}
}

func TestDetectLocalImportSource(t *testing.T) {
	dir := t.TempDir()
	qcow2Path := writeTempFile(t, dir, "image.qcow2", slices.Concat(utils.Qcow2Magic, make([]byte, 32)))
	tarPath := writeTempFile(t, dir, "image.tar", tarWrap(t, "payload.txt", []byte("payload")))
	gzipTarPath := writeTempFile(t, dir, "image.tar.gz", gzipWrap(t, tarWrap(t, "payload.txt", []byte("payload"))))
	invalidPath := writeTempFile(t, dir, "invalid.bin", []byte("not an archive"))

	tests := []struct {
		name     string
		path     string
		wantKind importSourceKind
		wantErr  bool
	}{
		{name: "qcow2", path: qcow2Path, wantKind: importSourceQcow2},
		{name: "tar", path: tarPath, wantKind: importSourceTar},
		{name: "gzip tar", path: gzipTarPath, wantKind: importSourceStream},
		{name: "invalid", path: invalidPath, wantErr: true},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := detectLocalImportSource(tt.path)
			if tt.wantErr {
				if err == nil {
					t.Fatalf("detectLocalImportSource(%q) unexpectedly succeeded", tt.path)
				}
				return
			}
			if err != nil {
				t.Fatalf("detectLocalImportSource(%q): %v", tt.path, err)
			}
			if got != tt.wantKind {
				t.Fatalf("detectLocalImportSource(%q) = %v, want %v", tt.path, got, tt.wantKind)
			}
		})
	}
}

func TestPlanLocalImportDetectsKindFromFirstFile(t *testing.T) {
	dir := t.TempDir()
	part1 := writeTempFile(t, dir, "part-1.qcow2", slices.Concat(utils.Qcow2Magic, make([]byte, 8)))
	part2 := writeTempFile(t, dir, "part-2.qcow2", []byte("second-part"))

	kind, err := planLocalImport([]string{part1, part2})
	if err != nil {
		t.Fatalf("planLocalImport: %v", err)
	}
	if kind != importSourceQcow2 {
		t.Fatalf("kind = %v, want %v", kind, importSourceQcow2)
	}
}

func gzipWrap(t *testing.T, data []byte) []byte {
	t.Helper()
	var buf bytes.Buffer
	gw := gzip.NewWriter(&buf)
	if _, err := gw.Write(data); err != nil {
		t.Fatal(err)
	}
	if err := gw.Close(); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

func tarWrap(t *testing.T, name string, data []byte) []byte {
	t.Helper()
	var buf bytes.Buffer
	tw := tar.NewWriter(&buf)
	if err := tw.WriteHeader(&tar.Header{
		Name: name,
		Mode: 0o644,
		Size: int64(len(data)),
	}); err != nil {
		t.Fatalf("WriteHeader: %v", err)
	}
	if _, err := tw.Write(data); err != nil {
		t.Fatalf("Write: %v", err)
	}
	if err := tw.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}
	return buf.Bytes()
}

func writeTempFile(t *testing.T, dir, name string, data []byte) string {
	t.Helper()
	path := filepath.Join(dir, name)
	if err := os.WriteFile(path, data, 0o644); err != nil {
		t.Fatalf("WriteFile: %v", err)
	}
	return path
}
