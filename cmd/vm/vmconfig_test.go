package vm

import (
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/spf13/pflag"

	"github.com/cocoonstack/cocoon/api"
	"github.com/cocoonstack/cocoon/config"
	"github.com/cocoonstack/cocoon/types"
)

func TestCreateRequestFromFlagsReadsEveryFlag(t *testing.T) {
	create := vmSubcommand(t, Handler{}, "create", "--fc", "--name", "v", "--cpu", "3", "--memory", "2G", "--storage", "20G", "--nics", "2", "--queue-size", "1024", "--disk-queue-size", "256",
		"--network", "net", "--bridge", "br0", "--no-direct-io", "--no-watchdog", "--no-balloon", "--windows", "--shared-memory", "--hugepages", "--mergeable", "--pci",
		"--cpu-weight", "10", "--cpu-quota-us", "150000", "--cpu-period-us", "50000", "--cpu-burst-us", "20000", "--cpuset-cpus", "0-3", "--user", "u", "--password", "p", "--data-disk", "size=1G,name=d")
	got, err := createRequestFromFlags(create, "img")
	if err != nil {
		t.Fatalf("createRequestFromFlags: %v", err)
	}
	want := api.CreateRequest{
		Image: "img", Hypervisor: config.HypervisorFirecracker, Name: "v", CPU: 3, Memory: 2 << 30, Storage: 20 << 30, NICs: 2, QueueSize: 1024, DiskQueueSize: 256,
		CPUWeight: 10, CPUQuotaUs: 150000, CPUPeriodUs: 50000, CPUBurstUs: 20000, CPUSetCPUs: "0-3",
		Network: "net", Bridge: "br0", User: "u", Password: "p",
		NoDirectIO: true, NoWatchdog: true, NoBalloon: true, Windows: true, SharedMemory: true, HugePages: true, Mergeable: true, PCI: true,
		DataDisks: []types.DataDiskSpec{{Size: 1 << 30, Name: "d"}},
	}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("request = %+v, want %+v", got, want)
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
			req, err := createRequestFromFlags(vmSubcommand(t, h, "create", tt.args...), "no-such-image")
			if err == nil {
				_, err = api.CreateVM(t.Context(), conf, req)
			}
			if err == nil || !strings.Contains(err.Error(), tt.want) {
				t.Fatalf("err = %v, want %q", err, tt.want)
			}
		})
	}
}

func TestCreateFlagDefaultsAreTheRequestDefaults(t *testing.T) {
	got, err := createRequestFromFlags(vmSubcommand(t, Handler{}, "create"), "")
	if err != nil || len(got.DataDisks) != 0 {
		t.Fatalf("createRequestFromFlags = %+v, %v", got, err)
	}
	got.DataDisks = nil
	want := api.CreateRequest{CPU: 2, Memory: 1 << 30, Storage: 10 << 30, NICs: 1, User: "root", Password: "cocoon"}
	if !reflect.DeepEqual(got, want) || !reflect.DeepEqual(api.DefaultCreateRequest(), want) {
		t.Errorf("request without flags = %+v and DefaultCreateRequest = %+v, want both %+v", got, api.DefaultCreateRequest(), want)
	}
}

func TestCreateRequestTakesTheBackendTheFlagNames(t *testing.T) {
	conf := &config.Config{UseFirecracker: true}
	for _, tt := range []struct {
		flags []string
		want  config.HypervisorType
	}{
		{nil, config.HypervisorFirecracker},
		{[]string{"--fc"}, config.HypervisorFirecracker},
		{[]string{"--fc=false"}, config.HypervisorCloudHypervisor},
	} {
		req, err := createRequestFromFlags(vmSubcommand(t, Handler{}, "create", tt.flags...), "")
		if got := req.Backend(conf); err != nil || got != tt.want {
			t.Errorf("flags %v under use_firecracker = %s, %v, want %s", tt.flags, got, err, tt.want)
		}
	}
}

func TestEveryCreateAndCloneFlagHasARequestField(t *testing.T) {
	tests := []struct {
		verb    string
		request any
		skip    []string
	}{
		{verb: "create", request: api.CreateRequest{}, skip: []string{"output"}},
		{verb: "clone", request: api.CloneRequest{}, skip: []string{"output", "from-dir"}},
	}
	for _, tt := range tests {
		t.Run(tt.verb, func(t *testing.T) {
			fields := jsonFields(reflect.TypeOf(tt.request))
			vmSubcommand(t, Handler{}, tt.verb).Flags().VisitAll(func(f *pflag.Flag) {
				name := strings.ReplaceAll(f.Name, "-", "_")
				switch f.Name {
				case "data-disk":
					name = "data_disks"
				case "fc":
					name = "hypervisor"
				}
				if !slices.Contains(tt.skip, f.Name) && !slices.Contains(fields, name) {
					t.Errorf("--%s has no request field %q", f.Name, name)
				}
			})
		})
	}
}

func TestCloneRequestFromFlagsReadsEveryFlag(t *testing.T) {
	clone := vmSubcommand(t, Handler{}, "clone", "--name", "c", "--queue-size", "1024", "--disk-queue-size", "256", "--network", "net", "--bridge", "br0", "--pull",
		"--no-direct-io=false", "--nics", "0", "--restore-mode", "copy", "--data-disk", "size=1G,name=d",
		"--cpu-weight", "10", "--cpu-quota-us", "150000", "--cpu-period-us", "50000", "--cpu-burst-us", "20000", "--cpuset-cpus", "0-3")
	got, err := cloneRequestFromFlags(clone)
	if err != nil {
		t.Fatalf("cloneRequestFromFlags: %v", err)
	}
	want := api.CloneRequest{
		Name: "c", QueueSize: 1024, DiskQueueSize: 256, Network: "net", Bridge: "br0", NICs: new(0), NoDirectIO: new(false),
		DataDisks: []types.DataDiskSpec{{Size: 1 << 30, Name: "d"}}, RestoreMode: "copy",
		CPUWeight: 10, CPUQuotaUs: 150000, CPUPeriodUs: 50000, CPUBurstUs: 20000, CPUSetCPUs: "0-3", Pull: true,
	}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("request = %+v, want %+v", got, want)
	}
}

func TestCloneRequestFromFlagsKeepsTheSnapshotsValuesByDefault(t *testing.T) {
	got, err := cloneRequestFromFlags(vmSubcommand(t, Handler{}, "clone"))
	if err != nil {
		t.Fatalf("cloneRequestFromFlags: %v", err)
	}
	if got.NICs != nil || got.NoDirectIO != nil {
		t.Errorf("NICs = %v, NoDirectIO = %v without their flags, want nil", got.NICs, got.NoDirectIO)
	}
}

func jsonFields(typ reflect.Type) []string {
	var names []string
	for f := range typ.Fields() {
		name, _, _ := strings.Cut(f.Tag.Get("json"), ",")
		switch {
		case f.Anonymous && name == "":
			names = append(names, jsonFields(f.Type)...)
		case name != "" && name != "-":
			names = append(names, name)
		}
	}
	return names
}
