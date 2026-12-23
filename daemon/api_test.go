package daemon

import (
	"bytes"
	"context"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/cocoonstack/cocoon/api"
	"github.com/cocoonstack/cocoon/config"
	"github.com/cocoonstack/cocoon/metering"
	"github.com/cocoonstack/cocoon/snapshot/localfile"
	"github.com/cocoonstack/cocoon/types"
	"github.com/cocoonstack/cocoon/utils"
)

// storeConf is one store for the whole test binary: the meta store opens once per process.
var storeConf *config.Config

func TestMain(m *testing.M) {
	dir, err := os.MkdirTemp("", "cocoond-api-")
	if err != nil {
		panic(err)
	}
	storeConf = &config.Config{RootDir: dir, RunDir: filepath.Join(dir, "run"), LogDir: filepath.Join(dir, "log")}
	code := m.Run()
	api.CloseMetaStore(context.Background())
	_ = os.RemoveAll(dir)
	os.Exit(code)
}

func TestReadsWaitForTheFirstPass(t *testing.T) {
	tests := []struct {
		name string
		path string
		want string
	}{
		{"vms", "/v1/vms", `{"vms":[{"backend":"fake-hv","id":"vm1"`},
		{"events", "/v1/events", "event: sync\ndata: {\"vms\":[{\"backend\":\"fake-hv\",\"id\":\"vm1\""},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				d := &Daemon{state: newCache()}
				ctx, cancel := context.WithCancel(t.Context())
				rec, done := serve(ctx, d, tt.path)

				synctest.Wait()
				if rec.Body.Len() != 0 {
					t.Fatalf("answered before the first pass: %q", rec.Body.String())
				}

				st := statusOf("vm1", types.VMStateRunning, 1, true)
				st.Backend = "fake-hv"
				d.state.publish([]VMStatus{st}, true, 0, time.Now())
				synctest.Wait()
				body := rec.Body.String()
				if !strings.HasPrefix(body, tt.want) {
					t.Fatalf("got %q, want prefix %q", body, tt.want)
				}
				if strings.Contains(body, "event: change") {
					t.Fatalf("the first pass replayed as changes after the sync: %q", body)
				}

				cancel()
				<-done
			})
		})
	}
}

func TestAPIShutdownEndsAnEventsStream(t *testing.T) {
	dir, err := os.MkdirTemp("/tmp", "cocoond-api-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(dir) })
	sock := filepath.Join(dir, "api.sock")
	d := &Daemon{conf: Config{APIAddr: sock, ShutdownTimeout: 2 * time.Second}, state: newCache()}
	d.state.publish(nil, true, 0, time.Now())
	ctx, cancel := context.WithCancel(t.Context())
	stop, err := d.serveAPI(ctx)
	if err != nil {
		t.Fatal(err)
	}
	hc := &http.Client{Transport: &http.Transport{DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
		return (&net.Dialer{}).DialContext(ctx, "unix", sock)
	}}}
	resp, err := hc.Get("http://cocoond/v1/events")
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	cancel()
	start := time.Now()
	stop()
	if took := time.Since(start); took >= d.conf.ShutdownTimeout {
		t.Fatalf("shutdown took %s, want the stream ended by the daemon ctx", took)
	}
}

func TestReadsUnblockOnAFailedFirstPass(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		d := &Daemon{state: newCache()}
		rec, done := serve(t.Context(), d, "/v1/vms")

		synctest.Wait()
		d.state.publish(nil, false, 0, time.Now())
		<-done
		if got := rec.Body.String(); got != "{\"vms\":[]}\n" {
			t.Fatalf("got %q, want the empty list the failed pass published", got)
		}
	})
}

func TestReadsReturnWhenTheClientLeavesBeforeTheFirstPass(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		d := &Daemon{state: newCache()}
		ctx, cancel := context.WithCancel(t.Context())
		rec, done := serve(ctx, d, "/v1/events")

		synctest.Wait()
		cancel()
		<-done
		if rec.Body.Len() != 0 {
			t.Fatalf("wrote to a client that left before the first pass: %q", rec.Body.String())
		}
	})
}

func TestWriteRoutesNeedTheWriteAPI(t *testing.T) {
	routes := []string{
		"POST /v1/vms", "DELETE /v1/vms/web", "POST /v1/vms/web/start", "POST /v1/vms/web/stop", "POST /v1/vms/web/resize",
		"POST /v1/vms/web/hibernate", "POST /v1/vms/web/restore", "POST /v1/vms/web/reconcile-stale-create",
		"POST /v1/vms/web/fs", "DELETE /v1/vms/web/fs/t", "POST /v1/vms/web/disks", "DELETE /v1/vms/web/disks/d",
		"POST /v1/vms/web/devices", "DELETE /v1/vms/web/devices/i", "POST /v1/vms/web/balloon", "POST /v1/vms/web/net",
		"POST /v1/vms/web/cgroup",
		"POST /v1/vms/web/snapshots", "DELETE /v1/snapshots/s1", "POST /v1/snapshots/s1/clone", "POST /v1/images", "DELETE /v1/images/i",
	}
	d := &Daemon{state: newCache()}
	for _, route := range routes {
		t.Run(route, func(t *testing.T) {
			method, path, _ := strings.Cut(route, " ")
			rec := httptest.NewRecorder()
			d.routes().ServeHTTP(rec, httptest.NewRequest(method, path, nil))
			if rec.Code != http.StatusNotFound && rec.Code != http.StatusMethodNotAllowed {
				t.Fatalf("status = %d, want the route not served", rec.Code)
			}
		})
	}
}

func TestRoutesOverAStore(t *testing.T) {
	hypers, err := api.InitAllHypervisors(t.Context(), storeConf)
	if err != nil {
		t.Fatal(err)
	}
	id := utils.GenerateID()
	name := "vm-" + id[:8]
	if err := hypers[0].PrereserveVM(t.Context(), id, &types.VMConfig{Name: name}, nil); err != nil {
		t.Fatal(err)
	}
	shared := utils.GenerateID()[:8]
	for _, twin := range []string{shared + "a", shared + "b"} {
		if err := hypers[0].PrereserveVM(t.Context(), twin, &types.VMConfig{Name: "vm-" + twin}, nil); err != nil {
			t.Fatal(err)
		}
	}
	store, err := api.MetaStore(storeConf)
	if err != nil {
		t.Fatal(err)
	}
	snaps, err := localfile.New(storeConf, metering.NopRecorder{}, store)
	if err != nil {
		t.Fatal(err)
	}
	snapID := utils.GenerateID()
	snapName := "snap-" + snapID[:8]
	if _, err := snaps.Create(t.Context(), &types.SnapshotConfig{ID: snapID, Name: snapName}, bytes.NewReader(make([]byte, 1024))); err != nil {
		t.Fatal(err)
	}
	for _, twin := range []string{shared + "a", shared + "b"} {
		if _, err := snaps.Create(t.Context(), &types.SnapshotConfig{ID: twin, Name: "snap-" + twin}, bytes.NewReader(nil)); err != nil {
			t.Fatal(err)
		}
	}
	noSnapshot := "snapshot " + snapName + ": snapshot not found"
	d := &Daemon{conf: Config{Conf: storeConf, WriteAPI: true}, state: newCache()}
	tests := []struct {
		name, method, path, body string
		want                     int
		wantBody                 string
	}{
		{"inspect by name", http.MethodGet, "/v1/vms/" + name, "", http.StatusOK, `"id":"` + id + `"`},
		{"inspect by id", http.MethodGet, "/v1/vms/" + id, "", http.StatusOK, `"name":"` + name + `"`},
		{"an id prefix is not a ref", http.MethodGet, "/v1/vms/" + id[:8], "", http.StatusNotFound, "vm not found"},
		{"an id prefix of two VMs", http.MethodGet, "/v1/vms/" + shared, "", http.StatusNotFound, "vm not found"},
		{"an id prefix of two snapshots", http.MethodGet, "/v1/snapshots/" + shared, "", http.StatusNotFound, "snapshot not found"},
		{"full list", http.MethodGet, "/v1/vms?view=full", "", http.StatusOK, `{"vms":[{`},
		{"unknown view", http.MethodGet, "/v1/vms?view=all", "", http.StatusBadRequest, "view must be full"},
		{"start a creating VM", http.MethodPost, "/v1/vms/" + name + "/start", "", http.StatusConflict, ""},
		{"stop without a body", http.MethodPost, "/v1/vms/" + name + "/stop", "", http.StatusConflict, ""},
		{"stop with force and no_escalate", http.MethodPost, "/v1/vms/" + name + "/stop", `{"force":true,"no_escalate":true}`, http.StatusBadRequest, ""},
		{"reconcile an id prefix", http.MethodPost, "/v1/vms/" + id[:8] + "/reconcile-stale-create", "", http.StatusOK, `{"outcome":"not-found"}`},
		{"remove with an unreadable force", http.MethodDelete, "/v1/vms/" + name + "?force=maybe", "", http.StatusBadRequest, "query force"},
		{"remove an unknown VM", http.MethodDelete, "/v1/vms/ghost", "", http.StatusNotFound, "vm not found"},
		{"create without a name", http.MethodPost, "/v1/vms", `{"image":"img"}`, http.StatusBadRequest, "name is required"},
		{"create with an unknown member", http.MethodPost, "/v1/vms", `{"name":"x","bogus":1}`, http.StatusBadRequest, "bogus"},
		{"create with a body over the limit", http.MethodPost, "/v1/vms", strings.Repeat(" ", maxRequestBytes+1), http.StatusBadRequest, "read request"},
		{"create below the memory floor", http.MethodPost, "/v1/vms", `{"name":"x","image":"img","memory":1}`, http.StatusBadRequest, "--memory must be at least 512M"},
		{"create with an unknown hypervisor", http.MethodPost, "/v1/vms", `{"name":"x","image":"img","hypervisor":"qemu"}`, http.StatusBadRequest, "unknown hypervisor"},
		{"net without nics", http.MethodPost, "/v1/vms/" + name + "/net", `{}`, http.StatusBadRequest, "nics is required"},
		{"cgroup without a weight", http.MethodPost, "/v1/vms/" + name + "/cgroup", `{}`, http.StatusBadRequest, "cpu_weight is required"},
		{"cgroup of a creating VM", http.MethodPost, "/v1/vms/" + name + "/cgroup", `{"cpu_weight":400}`, http.StatusConflict, "still being created"},
		{"snapshot without a name", http.MethodPost, "/v1/vms/" + name + "/snapshots", `{}`, http.StatusBadRequest, "name is required"},
		{"clone without a name", http.MethodPost, "/v1/snapshots/nope/clone", `{}`, http.StatusBadRequest, "name is required"},
		{"balloon without a target", http.MethodPost, "/v1/vms/" + name + "/balloon", `{}`, http.StatusBadRequest, "balloon size"},
		{"balloon over the percent range", http.MethodPost, "/v1/vms/" + name + "/balloon", `{"target":"100%"}`, http.StatusBadRequest, "percent must be an integer"},
		{"restore without a snapshot", http.MethodPost, "/v1/vms/" + name + "/restore", `{}`, http.StatusBadRequest, "snapshot is required"},
		{"restore a snapshot by name", http.MethodPost, "/v1/vms/" + name + "/restore", `{"snapshot":"` + snapName + `"}`, http.StatusNotFound, noSnapshot},
		{"attach a snapshot disk by name", http.MethodPost, "/v1/vms/" + name + "/disks", `{"from_snapshot":"` + snapName + `"}`, http.StatusNotFound, noSnapshot},
		{"attach a snapshot disk with a name", http.MethodPost, "/v1/vms/" + name + "/disks", `{"from_snapshot":"` + snapID + `","name":"d"}`, http.StatusBadRequest, "from_snapshot takes no path"},
		{"clone a snapshot by name", http.MethodPost, "/v1/snapshots/" + snapName + "/clone", `{"name":"x"}`, http.StatusNotFound, noSnapshot},
		{"remove a snapshot by name", http.MethodDelete, "/v1/snapshots/" + snapName, "", http.StatusNotFound, noSnapshot},
		{"remove a snapshot with a body", http.MethodDelete, "/v1/snapshots/" + snapID, `{"force":true}`, http.StatusBadRequest, "force"},
		{"reconcile with a body", http.MethodPost, "/v1/vms/" + name + "/reconcile-stale-create", `{"force":true}`, http.StatusBadRequest, "force"},
		{"inspect a snapshot by name", http.MethodGet, "/v1/snapshots/" + snapName, "", http.StatusNotFound, noSnapshot},
		{"inspect a snapshot", http.MethodGet, "/v1/snapshots/" + snapID, "", http.StatusOK, `"name":"` + snapName + `"`},
		{"snapshots by name", http.MethodGet, "/v1/snapshots?name=" + snapName, "", http.StatusOK, `{"snapshots":[{`},
		{"snapshots by an unknown name", http.MethodGet, "/v1/snapshots?name=nope", "", http.StatusOK, `{"snapshots":[]}`},
		{"snapshots of a VM without any", http.MethodGet, "/v1/snapshots?vm=" + name, "", http.StatusOK, `{"snapshots":[]}`},
		{"snapshots by a VM id prefix", http.MethodGet, "/v1/snapshots?vm=" + id[:8], "", http.StatusNotFound, "vm not found"},
		{"remove a snapshot", http.MethodDelete, "/v1/snapshots/" + snapID, "", http.StatusNoContent, ""},
		{"pull without a ref", http.MethodPost, "/v1/images", `{}`, http.StatusBadRequest, "invalid image reference"},
		{"image by an unknown ref", http.MethodGet, "/v1/images?ref=nope", "", http.StatusOK, `{"images":[]}`},
		{"info", http.MethodGet, "/v1/info", "", http.StatusOK, `"write_api":true`},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			rec := httptest.NewRecorder()
			d.routes().ServeHTTP(rec, httptest.NewRequest(tt.method, tt.path, strings.NewReader(tt.body)))
			if rec.Code != tt.want || !strings.Contains(rec.Body.String(), tt.wantBody) {
				t.Fatalf("%s %s = %d %s, want %d with %q", tt.method, tt.path, rec.Code, rec.Body.String(), tt.want, tt.wantBody)
			}
		})
	}
}

func serve(ctx context.Context, d *Daemon, path string) (*httptest.ResponseRecorder, <-chan struct{}) {
	rec := httptest.NewRecorder()
	done := make(chan struct{})
	go func() {
		defer close(done)
		d.routes().ServeHTTP(rec, httptest.NewRequestWithContext(ctx, http.MethodGet, path, nil))
	}()
	return rec, done
}
