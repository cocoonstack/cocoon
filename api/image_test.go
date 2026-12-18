package api

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"testing"

	imagebackend "github.com/cocoonstack/cocoon/images"
	"github.com/cocoonstack/cocoon/meta"
	"github.com/cocoonstack/cocoon/progress"
	"github.com/cocoonstack/cocoon/types"
	"github.com/cocoonstack/cocoon/utils"
)

func TestResolveImageOwnerMarksAMissingImage(t *testing.T) {
	backends := []imagebackend.Images{&fakeImageBackend{typ: "oci"}, &fakeImageBackend{typ: "cloudimg"}}
	_, _, err := resolveImageOwner(t.Context(), backends, "ghost")
	if want := `image "ghost": not found in any backend`; !errors.Is(err, imagebackend.ErrNotFound) || err.Error() != want {
		t.Fatalf("resolveImageOwner = %v, want ErrNotFound with %q", err, want)
	}
}

func TestImageByIDTakesOnlyAFullID(t *testing.T) {
	const id = "sha256:0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef"
	img := &types.Image{ID: id, Name: "ubuntu:24.04"}
	backends := []imagebackend.Images{&fakeImageBackend{typ: "oci", inspectByRef: map[string]*types.Image{id: img, "ubuntu:24.04": img, id[:20]: img}}}
	if got, err := imageByID(t.Context(), backends, id); err != nil || got != img {
		t.Fatalf("imageByID(id) = %v, %v", got, err)
	}
	for _, ref := range []string{"ubuntu:24.04", id[:20]} {
		if _, err := imageByID(t.Context(), backends, ref); !errors.Is(err, imagebackend.ErrNotFound) {
			t.Errorf("imageByID(%q) = %v, want ErrNotFound", ref, err)
		}
	}
}

func TestResolveImageMarksAnImageNoBackendHolds(t *testing.T) {
	missing := utils.WithKind(imagebackend.ErrNotFound, errors.New("no ghost"))
	tests := []struct {
		name     string
		cloudimg error
		wantIs   bool
		want     string
	}{
		{"every backend misses it", missing, true, `image "ghost" not resolved: oci: no ghost; cloudimg: no ghost`},
		{"one backend fails otherwise", errors.New("blob invalid"), false, `image "ghost" not resolved: oci: no ghost; cloudimg: blob invalid`},
		{"one backend finds the store busy", fmt.Errorf("read index: %w", meta.ErrBusy), false, `image "ghost" not resolved: oci: no ghost; cloudimg: read index: store busy`},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			backends := []imagebackend.Images{&fakeImageBackend{typ: "oci", configErr: missing}, &fakeImageBackend{typ: "cloudimg", configErr: tt.cloudimg}}
			_, _, _, err := resolveImage(t.Context(), backends, &types.VMConfig{Image: "ghost"})
			if errors.Is(err, imagebackend.ErrNotFound) != tt.wantIs || err.Error() != tt.want {
				t.Fatalf("resolveImage = %v, want ErrNotFound %v with %q", err, tt.wantIs, tt.want)
			}
			if !tt.wantIs && !errors.Is(err, tt.cloudimg) {
				t.Errorf("resolveImage = %v, want %v in the chain", err, tt.cloudimg)
			}
		})
	}
}

func TestDeleteImagesReturnsWhatItDeletedBeforeAnError(t *testing.T) {
	byRef := func(ref string) map[string]*types.Image { return map[string]*types.Image{ref: {ID: ref}} }
	oci := &fakeImageBackend{typ: "oci", inspectByRef: byRef("a")}
	cloudimg := &fakeImageBackend{typ: "cloudimg", inspectByRef: byRef("b"), deleteErr: errors.New("disk full")}
	deleted, err := deleteImages(t.Context(), []imagebackend.Images{oci, cloudimg}, []string{"b", "a"})
	if err == nil || err.Error() != "delete cloudimg: disk full" {
		t.Fatalf("err = %v, want the cloudimg failure", err)
	}
	if !slices.Equal(deleted, []string{"a"}) {
		t.Errorf("deleted = %v, want a, which is gone", deleted)
	}
}

func TestEnsureImageForceWhenDigestPinned(t *testing.T) {
	const (
		url    = "https://epoch.example/dl/simular/win11"
		digest = "sha256:adafd938488daa114be898848eb24b9b0afffc21ac18f8b11f3f0057644b11e1"
	)

	tests := []struct {
		name      string
		vmCfg     *types.VMConfig
		wantForce bool
	}{
		{
			name: "digest pinned -> force=true",
			vmCfg: &types.VMConfig{
				Image:       url,
				ImageDigest: digest,
				ImageType:   types.ImageTypeCloudImg,
			},
			wantForce: true,
		},
		{
			name: "no digest -> force=false",
			vmCfg: &types.VMConfig{
				Image:     url,
				ImageType: types.ImageTypeCloudImg,
			},
			wantForce: false,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			f := &fakeImageBackend{typ: types.ImageTypeCloudImg}
			ensureImage(t.Context(), []imagebackend.Images{f}, tt.vmCfg, true)
			if len(f.pullRefs) != 1 {
				t.Fatalf("Pull invocations = %d, want 1", len(f.pullRefs))
			}
			if f.pullRefs[0] != url {
				t.Errorf("Pull ref = %q, want %q", f.pullRefs[0], url)
			}
			if f.pullForce[0] != tt.wantForce {
				t.Errorf("Pull force = %v, want %v", f.pullForce[0], tt.wantForce)
			}
		})
	}
}

func TestEnsureImagePullsOnlyGoodShape(t *testing.T) {
	tests := []struct {
		name      string
		image     string
		imageType string
		wantPull  bool
	}{
		{"cloudimg bare OCI ref", "simular/win10:22h2-20260510", types.ImageTypeCloudImg, false},
		{"cloudimg local name", "win11", types.ImageTypeCloudImg, false},
		{"cloudimg non-http scheme", "file:///foo.img", types.ImageTypeCloudImg, false},
		{"oci malformed ref", "::bad::", types.ImageTypeOCI, false},
		{"cloudimg https url", "https://cloud-images.ubuntu.com/x.img", types.ImageTypeCloudImg, true},
		{"oci tagged ref", "ghcr.io/cocoonstack/cocoon/ubuntu:24.04", types.ImageTypeOCI, true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			f := &fakeImageBackend{typ: tt.imageType}
			ensureImage(t.Context(), []imagebackend.Images{f}, &types.VMConfig{Image: tt.image, ImageType: tt.imageType}, true)
			var want []string
			if tt.wantPull {
				want = []string{tt.image}
			}
			if !slices.Equal(f.pullRefs, want) {
				t.Errorf("Pull = %v, want %v", f.pullRefs, want)
			}
		})
	}
}

func TestEnsureImagePullsALocalDigestOnlyForMissingBlobs(t *testing.T) {
	const digest = "sha256:adafd938488daa114be898848eb24b9b0afffc21ac18f8b11f3f0057644b11e1"
	for haveBlobs, wantPulls := range map[bool]int{true: 0, false: 1} {
		f := &fakeImageBackend{
			typ: types.ImageTypeCloudImg,
			inspectByRef: map[string]*types.Image{
				digest: {ID: digest, Name: "win11", Type: types.ImageTypeCloudImg},
			},
		}
		ensureImage(t.Context(), []imagebackend.Images{f}, &types.VMConfig{
			Image:       "https://epoch.example/dl/simular/win11",
			ImageDigest: digest,
			ImageType:   types.ImageTypeCloudImg,
		}, haveBlobs)
		if len(f.pullRefs) != wantPulls {
			t.Errorf("haveBlobs=%v: Pull called %d time(s), want %d", haveBlobs, len(f.pullRefs), wantPulls)
		}
	}
}

type fakeImageBackend struct {
	imagebackend.Images
	typ          string
	inspectByRef map[string]*types.Image
	pullRefs     []string
	pullForce    []bool
	deleteErr    error
	configErr    error
}

func (f *fakeImageBackend) Type() string { return f.typ }

func (f *fakeImageBackend) Pull(_ context.Context, ref string, force bool, _ progress.Tracker) error {
	f.pullRefs = append(f.pullRefs, ref)
	f.pullForce = append(f.pullForce, force)
	return nil
}

func (f *fakeImageBackend) Delete(_ context.Context, refs []string) ([]string, error) {
	return refs, f.deleteErr
}

func (f *fakeImageBackend) Config(context.Context, *types.VMConfig) ([]*types.StorageConfig, *types.BootConfig, error) {
	return nil, nil, f.configErr
}

func (f *fakeImageBackend) Inspect(_ context.Context, ref string) (*types.Image, error) {
	return f.inspectByRef[ref], nil
}
