package vm

import (
	"encoding/json/v2"
	"path/filepath"
	"strings"
	"testing"

	"github.com/cocoonstack/cocoon/api"
	"github.com/cocoonstack/cocoon/config"
	"github.com/cocoonstack/cocoon/types"
)

func TestHypervisorFromFlagsFollowsTheFlagThenTheConfig(t *testing.T) {
	tests := []struct {
		name string
		conf config.Config
		args []string
		want config.HypervisorType
	}{
		{name: "default", want: config.HypervisorCloudHypervisor},
		{name: "--fc", args: []string{"--fc"}, want: config.HypervisorFirecracker},
		{name: "use_firecracker in the config", conf: config.Config{UseFirecracker: true}, want: config.HypervisorFirecracker},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			conf := tt.conf
			if got := hypervisorFromFlags(vmSubcommand(t, Handler{}, "create", tt.args...), &conf); got != tt.want {
				t.Errorf("hypervisorFromFlags = %s, want %s", got, tt.want)
			}
			if conf.UseFirecracker != tt.conf.UseFirecracker {
				t.Errorf("hypervisorFromFlags changed use_firecracker to %v", conf.UseFirecracker)
			}
		})
	}
}

func TestCreateVMRejectsFlagsBeforeResolvingTheImage(t *testing.T) {
	dir := t.TempDir()
	conf := &config.Config{RootDir: dir, RunDir: filepath.Join(dir, "run"), LogDir: filepath.Join(dir, "log")}
	h := Handler{ConfProvider: func() *config.Config { return conf }}
	tests := []struct {
		name string
		args []string
		want string
	}{
		{name: "negative nics", args: []string{"--nics", "-1"}, want: "--nics must be non-negative, got -1"},
		{name: "a flag the backend lacks", args: []string{"--fc", "--windows"}, want: "--fc and --windows are mutually exclusive"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			req, err := createRequestFromFlags(vmSubcommand(t, h, "create", tt.args...), conf, "no-such-image")
			if err == nil {
				_, err = api.CreateVM(t.Context(), conf, req)
			}
			if err == nil || !strings.Contains(err.Error(), tt.want) {
				t.Fatalf("err = %v, want %q", err, tt.want)
			}
		})
	}
}

func TestVMWithHintsKeepsVMFieldsAndHints(t *testing.T) {
	out, err := json.Marshal(vmWithHints{VM: &types.VM{ID: "vm1"}, Hints: []string{"echo 1 > /sys/bus/pci/rescan"}})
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
