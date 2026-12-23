package cloudimg

import (
	"bytes"
	"context"
	"encoding/json/v2"
	"errors"
	"fmt"
	"os/exec"

	"github.com/projecteru2/core/log"

	"github.com/cocoonstack/cocoon/utils"
)

// nonImageSignatures catches common payloads qemu-img would misclassify as raw.
var nonImageSignatures = []struct {
	prefix []byte
	desc   string
}{
	{[]byte("<!"), "content looks like HTML/XML, not a disk image"},
	{[]byte("<?"), "content looks like HTML/XML, not a disk image"},
	{[]byte("<h"), "content looks like HTML, not a disk image"},
	{[]byte("<H"), "content looks like HTML, not a disk image"},
	{utils.GzipMagic, "content is gzip-compressed (cloudimg does not auto-decompress)"},
	{[]byte("\xfd7zXZ\x00"), "content is xz-compressed (cloudimg does not auto-decompress)"},
	{[]byte("BZh"), "content is bzip2-compressed (cloudimg does not auto-decompress)"},
	{utils.ZstdMagic, "content is zstd-compressed (cloudimg does not auto-decompress)"},
	{[]byte("PK"), "content is a zip archive, not a disk image"},
	{[]byte("\x37\x7a\xbc\xaf\x27\x1c"), "content is a 7z archive, not a disk image"},
}

type sourceImageInfo struct {
	Format string
	Compat string // empty for non-qcow2
}

func sniffHead(head []byte) error {
	if len(head) < 4 {
		return fmt.Errorf("content too small to be a disk image (%d bytes)", len(head))
	}
	if bytes.HasPrefix(head, utils.Qcow2Magic) {
		return nil
	}
	for _, sig := range nonImageSignatures {
		if bytes.HasPrefix(head, sig.prefix) {
			return errors.New(sig.desc)
		}
	}
	return nil
}

func inspectImage(ctx context.Context, path string) (*sourceImageInfo, error) {
	hdr, isQcow2, err := utils.ReadQcow2Header(path)
	if err != nil {
		return nil, fmt.Errorf("open %s: %w", path, err)
	}
	if isQcow2 {
		compat, compatErr := qcow2Compat(hdr)
		if compatErr != nil {
			return nil, compatErr
		}
		return &sourceImageInfo{Format: "qcow2", Compat: compat}, nil
	}
	// Treating non-qcow2 as raw would corrupt the blob, so qemu-img distinguishes raw from vmdk/vdi/vhd.
	log.WithFunc("cloudimg.inspectImage").Debugf(ctx, "exec qemu-img info %s", path)
	cmd := exec.CommandContext(ctx, "qemu-img", "info", "--output=json", path) //nolint:gosec // path is controlled
	out, err := cmd.Output()
	if err != nil {
		return nil, fmt.Errorf("qemu-img info %s: %w", path, err)
	}
	var raw struct {
		Format string `json:"format"`
	}
	if err := json.Unmarshal(out, &raw); err != nil {
		return nil, fmt.Errorf("parse qemu-img info: %w", err)
	}
	if raw.Format != "raw" {
		return nil, fmt.Errorf("unsupported source format %q (expected qcow2 or raw)", raw.Format)
	}
	return &sourceImageInfo{Format: "raw"}, nil
}

func qcow2Compat(hdr utils.Qcow2Header) (string, error) {
	if hdr.HasBackingFile {
		return "", errors.New("qcow2 image has a backing file, which would pull a path it names on this host into the blob; flatten it with qemu-img convert first")
	}
	switch hdr.Version {
	case 2:
		return "0.10", nil
	case 3:
		return "1.1", nil
	default:
		return "", fmt.Errorf("unsupported qcow2 version %d", hdr.Version)
	}
}
