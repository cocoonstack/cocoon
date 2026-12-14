package api

import (
	"slices"
	"testing"

	"github.com/cocoonstack/cocoon/types"
)

func TestResizeHints(t *testing.T) {
	vm := func(storage int64, imageType string, windows bool) *types.VM {
		return &types.VM{Config: types.VMConfig{Storage: storage, ImageType: imageType, Windows: windows}}
	}
	tests := []struct {
		name          string
		before, after *types.VM
		want          []string
	}{
		{"cloud image disk grown", vm(10, types.ImageTypeCloudImg, false), vm(20, types.ImageTypeCloudImg, false), []string{cloudimgGrowHint}},
		{"windows disk grown", vm(10, types.ImageTypeCloudImg, true), vm(20, types.ImageTypeCloudImg, true), nil},
		{"oci disk grown", vm(10, types.ImageTypeOCI, false), vm(20, types.ImageTypeOCI, false), nil},
		{"cloud image disk kept", vm(10, types.ImageTypeCloudImg, false), vm(10, types.ImageTypeCloudImg, false), nil},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := ResizeHints(tt.before, tt.after); !slices.Equal(got, tt.want) {
				t.Errorf("ResizeHints = %q, want %q", got, tt.want)
			}
		})
	}
}
