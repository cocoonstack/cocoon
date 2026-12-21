package daemon

import (
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"

	"github.com/cocoonstack/cocoon/api"
	"github.com/cocoonstack/cocoon/extend/fs"
	"github.com/cocoonstack/cocoon/extend/vfio"
	"github.com/cocoonstack/cocoon/hypervisor"
)

func TestBodiesDecodeTheirMembers(t *testing.T) {
	tests := []struct {
		name, body string
		into, want any
	}{
		{"stop", `{"timeout_seconds":5,"force":true}`, new(stopBody), &stopBody{TimeoutSeconds: 5, Force: true}},
		{"stop no_escalate", `{"timeout_seconds":5,"no_escalate":true}`, new(stopBody), &stopBody{TimeoutSeconds: 5, NoEscalate: true}},
		{"resize", `{"cpu":2,"memory":3,"storage":4}`, new(hypervisor.ResizeSpec), &hypervisor.ResizeSpec{CPU: 2, Memory: 3, Storage: 4}},
		{"restore", `{"snapshot":"s","restore_mode":"copy"}`, new(api.RestoreRequest), &api.RestoreRequest{Snapshot: "s", RestoreMode: "copy"}},
		{"fs", `{"socket":"/s","tag":"t","num_queues":1,"queue_size":2}`, new(fs.Spec), &fs.Spec{Socket: "/s", Tag: "t", NumQueues: 1, QueueSize: 2}},
		{"disk", `{"path":"/d","name":"d","readonly":true,"direct_io":false}`, new(diskBody), &diskBody{Path: "/d", Name: "d", ReadOnly: true, DirectIO: new(false)}},
		{"device", `{"pci":"01:00.0","id":"gpu"}`, new(vfio.Spec), &vfio.Spec{PCI: "01:00.0", ID: "gpu"}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if err := decode(httptest.NewRequest(http.MethodPost, "/", strings.NewReader(tt.body)), tt.into); err != nil || !reflect.DeepEqual(tt.into, tt.want) {
				t.Fatalf("decode(%s) = %+v, %v; want %+v", tt.body, tt.into, err, tt.want)
			}
		})
	}
}
