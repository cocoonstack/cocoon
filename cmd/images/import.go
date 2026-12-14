package images

import (
	"archive/tar"
	"bufio"
	"bytes"
	"compress/gzip"
	"context"
	"fmt"
	"io"
	"os"

	"github.com/projecteru2/core/log"
	"github.com/spf13/cobra"

	"github.com/cocoonstack/cocoon/api"
	"github.com/cocoonstack/cocoon/config"
	"github.com/cocoonstack/cocoon/types"
	"github.com/cocoonstack/cocoon/utils"
)

func (h Handler) Import(cmd *cobra.Command, args []string) error {
	ctx, conf := h.Init(cmd)
	logger := log.WithFunc("cmd.images.import")

	name := args[0]
	files := args[1:]

	if len(files) > 0 {
		return h.importLocalFiles(ctx, conf, name, files...)
	}

	logger.Info(ctx, "importing from stdin ...")
	return h.importFromReader(ctx, conf, name, os.Stdin)
}

func (h Handler) importLocalFiles(ctx context.Context, conf *config.Config, name string, files ...string) error {
	logger := log.WithFunc("cmd.images.import")

	kind, err := planLocalImport(files)
	if err != nil {
		return err
	}

	switch kind {
	case importSourceQcow2:
		msg := "hashing " + files[0]
		if len(files) == 1 {
			logger.Infof(ctx, "importing qcow2 file %s ...", files[0])
		} else {
			logger.Infof(ctx, "importing split qcow2 parts (%d files) ...", len(files))
			msg = fmt.Sprintf("hashing split qcow2 parts (%d files)", len(files))
		}
		return api.ImportImageFiles(ctx, conf, name, types.ImageTypeCloudImg, cloudimgImportTracker(ctx, logger, name, msg), files...)
	case importSourceTar:
		if len(files) == 1 {
			logger.Infof(ctx, "importing tar file %s ...", files[0])
		} else {
			logger.Infof(ctx, "importing tar layers (%d files) ...", len(files))
		}
		pullMsg := func(total int) string { return fmt.Sprintf("importing %s (%d layer(s))", name, total) }
		return api.ImportImageFiles(ctx, conf, name, types.ImageTypeOCI, ociTracker(ctx, logger, name, pullMsg), files...)
	}
	return h.importLocalStream(ctx, conf, name, files[0])
}

func (h Handler) importLocalStream(ctx context.Context, conf *config.Config, name, filePath string) error {
	f, openErr := os.Open(filePath) //nolint:gosec
	if openErr != nil {
		return fmt.Errorf("open %s: %w", filePath, openErr)
	}
	defer f.Close() //nolint:errcheck

	logger := log.WithFunc("cmd.images.import")
	logger.Infof(ctx, "importing from %s ...", filePath)
	return h.importFromReader(ctx, conf, name, f)
}

func (h Handler) importFromReader(ctx context.Context, conf *config.Config, name string, r io.Reader) error {
	reader, typ, cleanup, err := detectReader(r)
	if err != nil {
		return fmt.Errorf("detect image type: %w", err)
	}
	defer cleanup()

	logger := log.WithFunc("cmd.images.import")
	if typ == importSourceQcow2 {
		return api.ImportImageStream(ctx, conf, name, types.ImageTypeCloudImg, cloudimgImportTracker(ctx, logger, name, "reading stream for "+name), reader)
	}
	pullMsg := func(int) string { return fmt.Sprintf("importing %s (1 layer from stream)", name) }
	return api.ImportImageStream(ctx, conf, name, types.ImageTypeOCI, ociTracker(ctx, logger, name, pullMsg), reader)
}

func planLocalImport(files []string) (importSourceKind, error) {
	kind, err := detectLocalImportSource(files[0])
	if err != nil {
		return 0, err
	}
	if kind == importSourceStream && len(files) > 1 {
		return 0, fmt.Errorf("gzip-wrapped imports accept exactly one file, got %d: gunzip split parts and tar layers first", len(files))
	}
	return kind, nil
}

func detectLocalImportSource(filePath string) (importSourceKind, error) {
	f, err := os.Open(filePath) //nolint:gosec
	if err != nil {
		return 0, fmt.Errorf("open %s: %w", filePath, err)
	}
	defer func() { _ = f.Close() }()

	head, err := utils.FileHead(f, 4)
	if err != nil {
		return 0, fmt.Errorf("peek %s: %w", filePath, err)
	}
	if bytes.HasPrefix(head, utils.GzipMagic) {
		return importSourceStream, nil
	}
	if bytes.HasPrefix(head, utils.Qcow2Magic) {
		return importSourceQcow2, nil
	}

	if _, err := tar.NewReader(f).Next(); err != nil {
		return 0, fmt.Errorf("cannot detect file type for %s (expected qcow2 or tar)", filePath)
	}
	return importSourceTar, nil
}

func detectReader(r io.Reader) (io.Reader, importSourceKind, func(), error) {
	br := bufio.NewReaderSize(r, 8192)

	cleanup := func() {}

	peek, err := br.Peek(2)
	if err != nil {
		return nil, 0, nil, fmt.Errorf("peek: %w", err)
	}

	inner := br
	if bytes.HasPrefix(peek, utils.GzipMagic) {
		gr, gzErr := gzip.NewReader(br)
		if gzErr != nil {
			return nil, 0, nil, fmt.Errorf("gzip: %w", gzErr)
		}
		cleanup = func() { _ = gr.Close() }
		inner = bufio.NewReaderSize(gr, 8192)
	}

	cpeek, err := inner.Peek(4)
	if err != nil {
		cleanup()
		return nil, 0, nil, fmt.Errorf("peek content: %w", err)
	}

	if bytes.HasPrefix(cpeek, utils.Qcow2Magic) {
		return inner, importSourceQcow2, cleanup, nil
	}

	return inner, importSourceTar, cleanup, nil
}
