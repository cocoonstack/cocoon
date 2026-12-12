package vm

import (
	"encoding/json/v2"
	"slices"
	"strings"
	"testing"

	"github.com/spf13/cobra"

	"github.com/cocoonstack/cocoon/hypervisor"
	"github.com/cocoonstack/cocoon/types"
)

func TestResizeSpecFromFlags(t *testing.T) {
	const gib = int64(1) << 30
	tests := []struct {
		name    string
		args    []string
		want    hypervisor.ResizeSpec
		wantErr string
	}{
		{name: "an omitted flag keeps its value", args: []string{"--memory", "8G"}, want: hypervisor.ResizeSpec{Memory: 8 * gib}},
		{name: "all three", args: []string{"--cpu", "4", "--memory", "8G", "--storage", "20G"}, want: hypervisor.ResizeSpec{CPU: 4, Memory: 8 * gib, Storage: 20 * gib}},
		{name: "an explicit zero vCPU count beside a valid size", args: []string{"--cpu", "0", "--memory", "8G"}, wantErr: "--cpu must be above zero"},
		{name: "an explicit zero size", args: []string{"--storage", "0"}, wantErr: "--storage must be above zero"},
		{name: "an empty size", args: []string{"--memory", ""}, wantErr: "--memory must be above zero"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			cmd := &cobra.Command{}
			cmd.Flags().Int("cpu", 0, "")
			cmd.Flags().String("memory", "", "")
			cmd.Flags().String("storage", "", "")
			if err := cmd.Flags().Parse(tt.args); err != nil {
				t.Fatalf("parse flags: %v", err)
			}

			got, err := resizeSpecFromFlags(cmd)

			if tt.wantErr != "" {
				if err == nil || !strings.Contains(err.Error(), tt.wantErr) {
					t.Fatalf("error = %v, want it to contain %q", err, tt.wantErr)
				}
				return
			}
			if err != nil || got != tt.want {
				t.Errorf("spec = %+v, %v; want %+v", got, err, tt.want)
			}
		})
	}
}

func TestResizeResultKeepsVMFieldsAndHints(t *testing.T) {
	out, err := json.Marshal(resizeResult{VM: &types.VM{ID: "vm1"}, Hints: []string{cloudimgGrowHint}})
	if err != nil {
		t.Fatal(err)
	}
	var got map[string]any
	if err := json.Unmarshal(out, &got); err != nil {
		t.Fatal(err)
	}
	if got["id"] != "vm1" || got["hints"] == nil {
		t.Fatalf("resize JSON = %s, want the VM fields at top level plus hints", out)
	}
}

func TestResizeHints(t *testing.T) {
	vm := func(storage int64, imageType string, windows bool) *types.VM {
		return &types.VM{Config: types.VMConfig{Config: types.Config{Storage: storage, ImageType: imageType, Windows: windows}}}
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
