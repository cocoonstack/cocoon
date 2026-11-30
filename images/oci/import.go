package oci

import (
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"io"
	"os"
	"path/filepath"

	"github.com/projecteru2/core/log"

	"github.com/cocoonstack/cocoon/images"
	"github.com/cocoonstack/cocoon/progress"
	"github.com/cocoonstack/cocoon/utils"
)

type tarImportJob struct {
	conf       *Config
	idx, total int
	label      string
	workDir    string
	tracker    progress.Tracker
	result     *pullLayerResult
}

func importTarLayers(ctx context.Context, conf *Config, store *images.Store[imageEntry], name string, tracker progress.Tracker, file ...string) error {
	for _, f := range file {
		if _, err := os.Stat(f); err != nil {
			return fmt.Errorf("file %s: %w", f, err)
		}
	}
	return importTars(ctx, conf, store, name, tracker, file, func(ctx context.Context, j tarImportJob) error {
		f, err := os.Open(j.label)
		if err != nil {
			return fmt.Errorf("open %s: %w", j.label, err)
		}
		defer f.Close() //nolint:errcheck
		return processTarReader(ctx, j, f)
	})
}

func importTarFromReader(ctx context.Context, conf *Config, store *images.Store[imageEntry], name string, tracker progress.Tracker, r io.Reader) error {
	return importTars(ctx, conf, store, name, tracker, []string{name}, func(ctx context.Context, j tarImportJob) error {
		return processTarReader(ctx, j, r)
	})
}

func importTars(ctx context.Context, conf *Config, store *images.Store[imageEntry], name string, tracker progress.Tracker, labels []string, process func(context.Context, tarImportJob) error) error {
	tracker.OnEvent(progress.Event{Phase: progress.PhasePull, Index: -1, Total: len(labels)})

	workDir, cleanup, err := conf.WorkDir("import-*")
	if err != nil {
		return err
	}
	defer cleanup()

	results, mapErr := utils.Map(ctx, labels, func(ctx context.Context, i int, label string) (pullLayerResult, error) {
		var r pullLayerResult
		err := process(ctx, tarImportJob{
			conf: conf, idx: i, total: len(labels),
			label: label, workDir: workDir, tracker: tracker, result: &r,
		})
		return r, err
	}, conf.PoolSize)
	if mapErr != nil {
		return fmt.Errorf("process layers: %w", mapErr)
	}

	return finishImport(ctx, conf, store, name, computeManifestDigest(results), results, tracker, "Imported")
}

func processTarReader(ctx context.Context, j tarImportJob, r io.Reader) error {
	logger := log.WithFunc("oci.processTarReader")

	j.result.index = j.idx

	layerDir := filepath.Join(j.workDir, fmt.Sprintf("layer-%d", j.idx))
	if err := os.MkdirAll(layerDir, 0o750); err != nil {
		return fmt.Errorf("create layer work dir: %w", err)
	}

	hasher := sha256.New()
	teeForHash := io.TeeReader(r, hasher)

	tmpErofsPath := filepath.Join(layerDir, fmt.Sprintf("layer-%d.erofs", j.idx))
	tmpUUID := uuidV5(fmt.Sprintf("import-%s-%d", j.label, j.idx))

	kernelPath, initrdPath, err := runErofsConversion(ctx, teeForHash, layerDir, fmt.Sprintf("import-%d", j.idx), tmpUUID, tmpErofsPath)
	if err != nil {
		return err
	}

	digestHex := blobHex(hex.EncodeToString(hasher.Sum(nil)))
	j.result.digest = images.NewDigest(digestHex)

	if utils.ValidFile(j.conf.BlobPath(digestHex)) {
		logger.Debugf(ctx, "Layer %d: sha256:%s already cached", j.idx, digestHex[:12])
		applyCachedLayerPaths(j.conf, j.result, digestHex)
	} else {
		j.result.erofsPath = tmpErofsPath
	}

	j.result.kernelPath = cmp.Or(j.result.kernelPath, kernelPath)
	j.result.initrdPath = cmp.Or(j.result.initrdPath, initrdPath)

	j.tracker.OnEvent(progress.Event{Phase: progress.PhaseLayer, Index: j.idx, Total: j.total, Digest: digestHex[:12]})
	return nil
}

func computeManifestDigest(results []pullLayerResult) images.Digest {
	h := sha256.New()
	for _, r := range results {
		h.Write([]byte(r.digest.Hex()))
	}
	return images.NewDigest(hex.EncodeToString(h.Sum(nil)))
}
