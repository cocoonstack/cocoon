package cloudimg

import (
	"bufio"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/projecteru2/core/log"

	"github.com/cocoonstack/cocoon/images"
	"github.com/cocoonstack/cocoon/progress"
	"github.com/cocoonstack/cocoon/utils"
)

const (
	urlDownloadTimeout       = 30 * time.Minute
	maxDownloadBytes   int64 = 20 << 30
	progressInterval         = 1 << 20
	sniffLen                 = 8
)

// Doer is the client contract DownloadBlob needs; *http.Client satisfies it, and cocoon-macos passes an authenticating registry client.
type Doer interface {
	Do(*http.Request) (*http.Response, error)
}

// DownloadBlob writes url into dst and returns its sha256 hex, using pullConns Range requests when the server honors them.
func DownloadBlob(ctx context.Context, client Doer, url string, dst *os.File, pullConns int, tracker progress.Tracker) (string, error) {
	logger := log.WithFunc("cloudimg.DownloadBlob")
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return "", fmt.Errorf("create request: %w", err)
	}
	req.Header.Set("Range", fmt.Sprintf("bytes=0-%d", sniffLen-1))
	resp, err := client.Do(req)
	if err != nil {
		return "", fmt.Errorf("http get %s: %w", url, err)
	}
	defer resp.Body.Close() //nolint:errcheck

	switch resp.StatusCode {
	case http.StatusOK:
		return streamBody(resp, dst, tracker)
	case http.StatusPartialContent:
	default:
		return "", statusError(url, resp)
	}
	size, ok := parseContentRangeSize(resp.Header.Get("Content-Range"))
	if !ok {
		logger.Debugf(ctx, "range reply for %s names no total size, falling back to a serial download", url)
		return downloadSerial(ctx, client, url, dst, tracker)
	}
	if size > maxDownloadBytes {
		return "", fmt.Errorf("download %s: exceeded max size (%d bytes)", url, maxDownloadBytes)
	}
	head, err := io.ReadAll(io.LimitReader(resp.Body, sniffLen))
	if err != nil {
		return "", fmt.Errorf("read range probe body for %s: %w", url, err)
	}
	if err := sniffHead(head); err != nil {
		return "", fmt.Errorf("download %s: %w", url, err)
	}

	logger.Debugf(ctx, "downloading %s in %d parallel range(s)", url, pullConns)
	ver := objectVersion{size: size, validator: objectValidator(resp.Header)}
	// The post-redirect URL spares each range request the redirect chain.
	if err := downloadRangesParallel(ctx, client, resp.Request.URL.String(), dst, ver, pullConns, tracker); err != nil {
		return "", err
	}
	return hashDigest(dst)
}

type progressCounter struct {
	mu         sync.Mutex
	written    int64
	lastReport int64
	total      int64
	tracker    progress.Tracker
}

func (pc *progressCounter) add(n int64) {
	pc.mu.Lock()
	pc.written += n
	report := pc.written-pc.lastReport >= progressInterval
	if report {
		pc.lastReport = pc.written
	}
	done := pc.written
	pc.mu.Unlock()
	// Emit outside the lock: the tracker callback is user-supplied and must not serialize the range workers.
	if report {
		pc.tracker.OnEvent(progress.Event{
			Phase:      progress.PhaseDownload,
			BytesTotal: pc.total,
			BytesDone:  done,
		})
	}
}

type countingWriter struct {
	w  io.Writer
	pc *progressCounter
}

func (cw countingWriter) Write(p []byte) (int, error) {
	n, err := cw.w.Write(p)
	cw.pc.add(int64(n))
	return n, err
}

func pull(ctx context.Context, conf *Config, store *images.Store[imageEntry], url string, force bool, tracker progress.Tracker) error {
	logger := log.WithFunc("cloudimg.pull")

	if !force {
		var skip bool
		if err := store.View(ctx, func(idx *imageIndex) error {
			if _, entry, ok := images.LookupOne(idx.Images, url); ok {
				blobPath := conf.BlobPath(entry.ContentSum.Hex())
				if utils.ValidFile(blobPath) {
					logger.Debugf(ctx, "image %s already cached, skipping", url)
					skip = true
				}
			}
			return nil
		}); err != nil {
			return err
		}
		if skip {
			return nil
		}
	}

	tmpFile, tmpPath, cleanup, err := conf.TempFile("pull-*.img")
	if err != nil {
		return err
	}
	defer cleanup()

	digestHex, err := DownloadBlob(ctx, &http.Client{Timeout: urlDownloadTimeout}, url, tmpFile, conf.PullConns, tracker)
	if err != nil {
		return err
	}
	if err := commit(ctx, conf, store, url, tracker, tmpPath, digestHex); err != nil {
		return err
	}
	logger.Infof(ctx, "pull complete: %s -> sha256:%s", url, digestHex)
	return nil
}

// downloadSerial re-requests url without a Range header when a partial reply named no total size.
func downloadSerial(ctx context.Context, client Doer, url string, dst *os.File, tracker progress.Tracker) (string, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return "", fmt.Errorf("create request: %w", err)
	}
	resp, err := client.Do(req)
	if err != nil {
		return "", fmt.Errorf("http get %s: %w", url, err)
	}
	defer resp.Body.Close() //nolint:errcheck
	if resp.StatusCode != http.StatusOK {
		return "", statusError(url, resp)
	}
	return streamBody(resp, dst, tracker)
}

// statusError marks a 404 with images.ErrNotFound: the URL names no image.
func statusError(url string, resp *http.Response) error {
	err := fmt.Errorf("http get %s: status %s", url, resp.Status)
	if resp.StatusCode == http.StatusNotFound {
		return utils.WithKind(images.ErrNotFound, err)
	}
	return err
}

func streamBody(resp *http.Response, dst *os.File, tracker progress.Tracker) (string, error) {
	url := resp.Request.URL.String()
	tracker.OnEvent(progress.Event{Phase: progress.PhaseDownload, BytesTotal: resp.ContentLength})
	body := bufio.NewReader(io.LimitReader(resp.Body, maxDownloadBytes+1))
	head, err := body.Peek(sniffLen)
	if err != nil && !errors.Is(err, io.EOF) {
		return "", fmt.Errorf("download %s: %w", url, err)
	}
	if err = sniffHead(head); err != nil {
		return "", fmt.Errorf("download %s: %w", url, err)
	}

	h := sha256.New()
	pw := countingWriter{w: dst, pc: &progressCounter{total: max(resp.ContentLength, 0), tracker: tracker}}
	written, err := io.Copy(pw, io.TeeReader(body, h))
	if err != nil {
		return "", fmt.Errorf("download %s: %w", url, err)
	}
	if written > maxDownloadBytes {
		return "", fmt.Errorf("download %s: exceeded max size (%d bytes)", url, maxDownloadBytes)
	}
	tracker.OnEvent(progress.Event{Phase: progress.PhaseDownload, BytesTotal: resp.ContentLength, BytesDone: written})
	return hex.EncodeToString(h.Sum(nil)), nil
}

func downloadRangesParallel(ctx context.Context, client Doer, url string, dst *os.File, ver objectVersion, pullConns int, tracker progress.Tracker) error {
	if err := dst.Truncate(ver.size); err != nil {
		return fmt.Errorf("truncate temp file: %w", err)
	}

	tracker.OnEvent(progress.Event{Phase: progress.PhaseDownload, BytesTotal: ver.size})
	pc := &progressCounter{total: ver.size, tracker: tracker}

	ranges := splitRanges(ver.size, pullConns)
	if _, err := utils.Map(ctx, ranges, func(ctx context.Context, _ int, r [2]int64) (struct{}, error) {
		return struct{}{}, downloadRange(ctx, client, url, dst, r, ver, pc)
	}, pullConns); err != nil {
		return fmt.Errorf("download %s: %w", url, err)
	}

	tracker.OnEvent(progress.Event{Phase: progress.PhaseDownload, BytesTotal: ver.size, BytesDone: ver.size})
	return nil
}

func downloadRange(ctx context.Context, client Doer, url string, dst *os.File, r [2]int64, ver objectVersion, pc *progressCounter) error {
	start, end := r[0], r[1]
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return fmt.Errorf("create range request: %w", err)
	}
	req.Header.Set("Range", fmt.Sprintf("bytes=%d-%d", start, end))

	resp, err := client.Do(req)
	if err != nil {
		return fmt.Errorf("http get range %d-%d: %w", start, end, err)
	}
	defer resp.Body.Close() //nolint:errcheck

	w := countingWriter{w: io.NewOffsetWriter(dst, start), pc: pc}
	return copyRangeBody(resp, w, start, end, ver)
}

// hashDigest re-reads dst from disk: scattered parallel writes can't feed a streaming hasher, and hashing the file verifies what actually landed.
func hashDigest(dst *os.File) (string, error) {
	if _, err := dst.Seek(0, io.SeekStart); err != nil {
		return "", fmt.Errorf("seek temp file: %w", err)
	}
	h := sha256.New()
	if _, err := io.Copy(h, dst); err != nil {
		return "", fmt.Errorf("hash temp file: %w", err)
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}

// parseContentRangeSize extracts the total size from a "Content-Range: bytes 0-0/12345" header value.
func parseContentRangeSize(v string) (int64, bool) {
	_, total, _ := strings.CutLast(v, "/")
	size, err := strconv.ParseInt(total, 10, 64)
	if err != nil || size <= 0 {
		return 0, false
	}
	return size, true
}
