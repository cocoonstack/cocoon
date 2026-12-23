package daemon

import (
	"cmp"
	"context"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"errors"
	"fmt"
	"io/fs"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"time"

	"github.com/projecteru2/core/log"

	"github.com/cocoonstack/cocoon/api"
	"github.com/cocoonstack/cocoon/version"
)

const (
	apiReadHeaderTimeout = 5 * time.Second

	// healthStaleFactor bounds how many reconcile intervals may elapse before /healthz reports unready.
	healthStaleFactor = 3

	// defaultAPISockMode keeps the socket group-accessible; filesystem permissions are the authorization boundary.
	defaultAPISockMode = 0o660
	apiDirMode         = 0o750
)

// vmsResponse is the /v1/vms body and the stream's opening snapshot.
type vmsResponse struct {
	VMs []VMStatus `json:"vms"`
}

// Degraded does not affect OK.
type healthResponse struct {
	OK       bool      `json:"ok"`
	Degraded int       `json:"degraded"`
	LastPass time.Time `json:"last_pass"`
	VMs      int       `json:"vms"`
}

type infoResponse struct {
	Version  string `json:"version"`
	Revision string `json:"revision"`
	WriteAPI bool   `json:"write_api"`
}

// serveAPI starts the unix-socket API and returns its shutdown hook.
func (d *Daemon) serveAPI(ctx context.Context) (func(), error) {
	ln, err := d.listen()
	if err != nil {
		return nil, err
	}
	logger := log.WithFunc("daemon.serveAPI")
	srv := &http.Server{Handler: d.routes(), ReadHeaderTimeout: apiReadHeaderTimeout, BaseContext: func(net.Listener) context.Context { return ctx }}
	go func() {
		if err := srv.Serve(ln); err != nil && !errors.Is(err, http.ErrServerClosed) {
			logger.Error(ctx, err, "api server")
		}
	}()
	logger.Infof(ctx, "api on %s (write api: %t)", d.conf.APIAddr, d.conf.WriteAPI)
	return func() {
		// Shutdown waits for the writes in flight; streams already ended with ctx.
		shutCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), d.conf.ShutdownTimeout)
		defer cancel()
		if err := srv.Shutdown(shutCtx); err != nil {
			logger.Warnf(ctx, "api requests still running after %s are cut short: %v", d.conf.ShutdownTimeout, err)
		}
		_ = os.Remove(d.conf.APIAddr)
	}, nil
}

// listen binds the unix socket, clearing a socket the previous instance left behind — the daemon lock proves no peer owns it.
func (d *Daemon) listen() (net.Listener, error) {
	if err := os.MkdirAll(filepath.Dir(d.conf.APIAddr), apiDirMode); err != nil {
		return nil, err
	}
	if err := os.Remove(d.conf.APIAddr); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return nil, err
	}
	ln, err := net.Listen("unix", d.conf.APIAddr)
	if err != nil {
		return nil, err
	}
	mode := cmp.Or(fs.FileMode(d.conf.APISockMode), defaultAPISockMode)
	if err := os.Chmod(d.conf.APIAddr, mode); err != nil {
		_ = ln.Close()
		return nil, err
	}
	return ln, nil
}

func (d *Daemon) routes() http.Handler {
	mux, v := http.NewServeMux(), verbs{conf: d.conf.Conf}
	mux.HandleFunc("GET /healthz", d.handleHealth)
	mux.HandleFunc("GET /v1/info", readVerb(d.info))
	mux.HandleFunc("GET /v1/vms", d.handleVMs)
	mux.HandleFunc("GET /v1/vms/{vm}", readVerb(v.onVM(v.inspectVM)))
	mux.HandleFunc("GET /v1/events", d.handleEvents)
	mux.HandleFunc("GET /v1/snapshots", readVerb(v.listSnapshots))
	mux.HandleFunc("GET /v1/snapshots/{id}", readVerb(v.inspectSnapshot))
	mux.HandleFunc("GET /v1/images", readVerb(v.listImages))
	mux.HandleFunc("GET /v1/images/{id}", readVerb(v.inspectImage))
	if !d.conf.WriteAPI {
		return mux
	}
	mux.HandleFunc("POST /v1/vms", writeVerb(http.StatusCreated, v.createVM))
	mux.HandleFunc("DELETE /v1/vms/{vm}", writeVerb(http.StatusNoContent, v.onVM(v.deleteVM)))
	mux.HandleFunc("POST /v1/vms/{vm}/start", writeVerb(http.StatusOK, v.onVM(v.startVM)))
	mux.HandleFunc("POST /v1/vms/{vm}/stop", writeVerb(http.StatusOK, v.onVM(v.stopVM)))
	mux.HandleFunc("POST /v1/vms/{vm}/resize", writeVerb(http.StatusOK, v.onVM(v.resizeVM)))
	mux.HandleFunc("POST /v1/vms/{vm}/hibernate", writeVerb(http.StatusCreated, v.onVM(v.capture(api.HibernateVM))))
	mux.HandleFunc("POST /v1/vms/{vm}/restore", writeVerb(http.StatusOK, v.onVM(v.restoreVM)))
	mux.HandleFunc("POST /v1/vms/{vm}/reconcile-stale-create", writeVerb(http.StatusOK, v.reconcileStaleCreate))
	mux.HandleFunc("POST /v1/vms/{vm}/fs", writeVerb(http.StatusCreated, v.onVM(v.attachFS)))
	mux.HandleFunc("DELETE /v1/vms/{vm}/fs/{tag}", writeVerb(http.StatusNoContent, v.onVM(v.detachFS)))
	mux.HandleFunc("POST /v1/vms/{vm}/disks", writeVerb(http.StatusCreated, v.onVM(v.attachDisk)))
	mux.HandleFunc("DELETE /v1/vms/{vm}/disks/{name}", writeVerb(http.StatusNoContent, v.onVM(v.detachDisk)))
	mux.HandleFunc("POST /v1/vms/{vm}/devices", writeVerb(http.StatusCreated, v.onVM(v.attachDevice)))
	mux.HandleFunc("DELETE /v1/vms/{vm}/devices/{id}", writeVerb(http.StatusNoContent, v.onVM(v.detachDevice)))
	mux.HandleFunc("POST /v1/vms/{vm}/balloon", writeVerb(http.StatusOK, v.onVM(v.balloonVM)))
	mux.HandleFunc("POST /v1/vms/{vm}/cgroup", writeVerb(http.StatusOK, v.onVM(v.cgroupVM)))
	mux.HandleFunc("POST /v1/vms/{vm}/net", writeVerb(http.StatusOK, v.onVM(v.netResizeVM)))
	mux.HandleFunc("POST /v1/vms/{vm}/snapshots", writeVerb(http.StatusCreated, v.onVM(v.capture(api.SaveSnapshot))))
	mux.HandleFunc("DELETE /v1/snapshots/{id}", writeVerb(http.StatusNoContent, v.deleteByID(api.SnapshotByID, api.DeleteSnapshots)))
	mux.HandleFunc("POST /v1/snapshots/{id}/clone", writeVerb(http.StatusCreated, v.cloneVM))
	mux.HandleFunc("POST /v1/images", writeVerb(http.StatusOK, v.pullImage))
	mux.HandleFunc("DELETE /v1/images/{id}", writeVerb(http.StatusNoContent, v.deleteByID(api.ImageByID, api.DeleteImages)))
	return mux
}

func (d *Daemon) info(context.Context, *http.Request) (any, error) {
	return infoResponse{Version: version.VERSION, Revision: version.REVISION, WriteAPI: d.conf.WriteAPI}, nil
}

func (d *Daemon) handleHealth(w http.ResponseWriter, _ *http.Request) {
	all, h := d.state.snapshot()
	ok := h.ok && time.Since(h.lastPass) < healthStaleFactor*d.conf.ReconcileInterval
	status := http.StatusOK
	if !ok {
		status = http.StatusServiceUnavailable
	}
	writeJSON(w, status, healthResponse{OK: ok, Degraded: h.degraded, LastPass: h.lastPass, VMs: len(all)})
}

func (d *Daemon) handleVMs(w http.ResponseWriter, r *http.Request) {
	if r.URL.Query().Get("view") != "" {
		readVerb(verbs{conf: d.conf.Conf}.listVMs)(w, r)
		return
	}
	if d.state.waitReady(r.Context()) != nil {
		return
	}
	all, _ := d.state.snapshot()
	writeJSON(w, http.StatusOK, vmsResponse{VMs: all})
}

// handleEvents streams changes after an opening snapshot; it replays nothing, so a reconnecting client diffs per-VM generations against the fresh snapshot.
func (d *Daemon) handleEvents(w http.ResponseWriter, r *http.Request) {
	if d.state.waitReady(r.Context()) != nil {
		return
	}
	events, release := d.state.subscribe()
	defer release()

	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("Cache-Control", "no-cache")
	rc := http.NewResponseController(w)

	all, _ := d.state.snapshot()
	if err := writeSSE(w, rc, "sync", vmsResponse{VMs: all}); err != nil {
		return
	}
	for {
		select {
		case <-r.Context().Done():
			return
		case ev, ok := <-events:
			if !ok {
				return
			}
			if err := writeSSE(w, rc, "change", ev); err != nil {
				return
			}
		}
	}
}

func writeSSE(w http.ResponseWriter, rc *http.ResponseController, event string, payload any) error {
	data, err := json.Marshal(payload, json.Deterministic(true))
	if err != nil {
		return err
	}
	if _, err := fmt.Fprintf(w, "event: %s\ndata: %s\n\n", event, data); err != nil {
		return err
	}
	return rc.Flush()
}

func writeJSON(w http.ResponseWriter, status int, payload any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.MarshalEncode(jsontext.NewEncoder(w), payload, json.Deterministic(true))
}
