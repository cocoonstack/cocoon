package vm

import (
	"path/filepath"
	"strings"
	"testing"

	"github.com/spf13/cobra"

	"github.com/cocoonstack/cocoon/api"
	"github.com/cocoonstack/cocoon/config"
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

func vmSubcommand(t *testing.T, h Handler, name string, args ...string) *cobra.Command {
	t.Helper()
	sub, _, err := Command(h).Find([]string{name})
	if err != nil {
		t.Fatalf("find %s: %v", name, err)
	}
	if err := sub.ParseFlags(args); err != nil {
		t.Fatalf("parse %v: %v", args, err)
	}
	return sub
}
