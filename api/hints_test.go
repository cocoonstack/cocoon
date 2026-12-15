package api

import (
	"encoding/json/v2"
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
			if got := resizeHints(tt.before, tt.after); !slices.Equal(got, tt.want) {
				t.Errorf("resizeHints = %q, want %q", got, tt.want)
			}
		})
	}
}

func TestVMWithHintsKeepsVMFieldsAndHints(t *testing.T) {
	out, err := json.Marshal(VMWithHints{VM: &types.VM{ID: "vm1"}, Hints: []string{pciRescanHint}})
	if err != nil {
		t.Fatal(err)
	}
	var got map[string]any
	if err := json.Unmarshal(out, &got); err != nil {
		t.Fatal(err)
	}
	if got["id"] != "vm1" || got["hints"] == nil {
		t.Fatalf("JSON = %s, want the VM fields at top level plus hints", out)
	}
}
