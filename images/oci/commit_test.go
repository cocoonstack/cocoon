package oci

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/cocoonstack/cocoon/images"
	"github.com/cocoonstack/cocoon/utils"
)

func TestCommitBlobsKeepsPublishedBlob(t *testing.T) {
	root := t.TempDir()
	conf := NewConfig(root, 1)
	if err := conf.EnsureDirs(); err != nil {
		t.Fatalf("EnsureDirs(): %v", err)
	}
	digestHex := blobHex("0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef")

	for _, content := range []string{"first", "second"} {
		tmp := filepath.Join(root, content+".erofs")
		if err := os.WriteFile(tmp, []byte(content), 0o644); err != nil {
			t.Fatalf("WriteFile(%s): %v", tmp, err)
		}
		if err := commitBlobs(conf, []pullLayerResult{{digest: images.NewDigest(digestHex), erofsPath: tmp}}); err != nil {
			t.Fatalf("commitBlobs(%s): %v", content, err)
		}
	}

	got, err := os.ReadFile(conf.BlobPath(digestHex))
	if err != nil {
		t.Fatalf("ReadFile(blob): %v", err)
	}
	if string(got) != "first" {
		t.Fatalf("published blob = %q, want %q", got, "first")
	}
}

func TestCommitBlobsPublishesTheBlobAfterItsBootFiles(t *testing.T) {
	conf := NewConfig(t.TempDir(), 1)
	if err := conf.EnsureDirs(); err != nil {
		t.Fatal(err)
	}
	digestHex, dir := blobHex("layer"), t.TempDir()
	result := pullLayerResult{
		digest:     images.NewDigest(digestHex),
		erofsPath:  filepath.Join(dir, "layer.erofs"),
		initrdPath: filepath.Join(dir, "initrd.img"),
	}
	for _, path := range []string{result.erofsPath, result.initrdPath, conf.BootDir(digestHex)} {
		if err := os.WriteFile(path, []byte("x"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	if err := commitBlobs(conf, []pullLayerResult{result}); err == nil {
		t.Fatal("commitBlobs = nil, want the boot dir to fail")
	}
	if utils.ValidFile(conf.BlobPath(digestHex)) {
		t.Error("the layer reads as cached without its boot files")
	}
}
