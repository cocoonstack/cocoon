package daemon

import (
	"context"
	"encoding/json/v2"
	"errors"
	"io"
	"net/http"
	"slices"

	"github.com/cocoonstack/cocoon/api"
	"github.com/cocoonstack/cocoon/config"
	"github.com/cocoonstack/cocoon/extend/balloon"
	"github.com/cocoonstack/cocoon/extend/disk"
	"github.com/cocoonstack/cocoon/extend/fs"
	"github.com/cocoonstack/cocoon/extend/netresize"
	"github.com/cocoonstack/cocoon/extend/vfio"
	"github.com/cocoonstack/cocoon/hypervisor"
	"github.com/cocoonstack/cocoon/images"
	"github.com/cocoonstack/cocoon/meta"
	"github.com/cocoonstack/cocoon/snapshot"
	"github.com/cocoonstack/cocoon/snapshot/localfile"
	"github.com/cocoonstack/cocoon/utils"
)

const (
	maxRequestBytes = 1 << 20
	// busyRetryAfter is the Retry-After of a 503: a busy meta store frees within a lock wait.
	busyRetryAfter = "1"
)

// errorStatuses maps a sentinel in a verb's error chain to the status a client branches on: the first matching row wins.
var errorStatuses = []struct {
	status int
	errs   []error
}{
	{http.StatusServiceUnavailable, []error{meta.ErrBusy}},
	{http.StatusInsufficientStorage, []error{meta.ErrNoSpace}},
	{http.StatusBadRequest, []error{
		utils.ErrInvalid, fs.ErrUnsupportedBackend, vfio.ErrUnsupportedBackend, disk.ErrUnsupportedBackend,
		netresize.ErrUnsupportedBackend, balloon.ErrUnsupported,
	}},
	{http.StatusNotFound, []error{hypervisor.ErrNotFound, snapshot.ErrNotFound, images.ErrNotFound, hypervisor.ErrNotAttached, localfile.ErrTombstoned}},
	{http.StatusConflict, []error{
		hypervisor.ErrExists, snapshot.ErrExists, hypervisor.ErrAttachConflict, snapshot.ErrInUse, hypervisor.ErrHotAttached, hypervisor.ErrEjectPending,
		hypervisor.ErrAmbiguous, images.ErrAmbiguous, hypervisor.ErrStateConflict, hypervisor.ErrNotRunning, meta.ErrConflict,
	}},
}

type errorResponse struct {
	Error string `json:"error"`
}

// verbFunc runs one verb for a request and returns its response body, nil for none.
type verbFunc func(ctx context.Context, r *http.Request) (any, error)

type vmVerbFunc[B any] func(ctx context.Context, r *http.Request, id string, body B) (any, error)

type byIDFunc[T any] func(ctx context.Context, conf *config.Config, id string) (T, error)

type removeFunc func(ctx context.Context, conf *config.Config, refs []string) ([]string, error)

type verbs struct {
	conf *config.Config
}

// onVM makes fn a verb on {vm}: it decodes the body into B and passes the VM's full ID, refusing a ref that is only an ID prefix.
func (v verbs) onVM[B any](fn vmVerbFunc[B]) verbFunc {
	return func(ctx context.Context, r *http.Request) (any, error) {
		var body B
		if err := decode(r, &body); err != nil {
			return nil, err
		}
		id, err := api.ResolveVMID(ctx, v.conf, r.PathValue("vm"))
		if err != nil {
			return nil, err
		}
		return fn(ctx, r, id, body)
	}
}

// deleteByID makes del a verb on {id}; byID refuses a ref that is not a full ID.
func (v verbs) deleteByID[T any](byID byIDFunc[T], del removeFunc) verbFunc {
	return func(ctx context.Context, r *http.Request) (any, error) {
		if err := decode(r, &struct{}{}); err != nil {
			return nil, err
		}
		id := r.PathValue("id")
		if _, err := byID(ctx, v.conf, id); err != nil {
			return nil, err
		}
		_, err := del(ctx, v.conf, []string{id})
		return nil, err
	}
}

func readVerb(fn verbFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		out, err := fn(r.Context(), r)
		respond(w, http.StatusOK, out, err)
	}
}

// writeVerb runs fn on a context that neither the client's disconnect nor the daemon's shutdown cancels, so a client that leaves sets off no rollback.
func writeVerb(status int, fn verbFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		out, err := fn(context.WithoutCancel(r.Context()), r)
		respond(w, status, out, err)
	}
}

func respond(w http.ResponseWriter, status int, out any, err error) {
	switch {
	case err != nil:
		code := errorStatus(err)
		if code == http.StatusServiceUnavailable {
			w.Header().Set("Retry-After", busyRetryAfter)
		}
		writeJSON(w, code, errorResponse{Error: err.Error()})
	case out == nil:
		w.WriteHeader(status)
	default:
		writeJSON(w, status, out)
	}
}

func errorStatus(err error) int {
	for _, row := range errorStatuses {
		if slices.ContainsFunc(row.errs, func(target error) bool { return errors.Is(err, target) }) {
			return row.status
		}
	}
	return http.StatusInternalServerError
}

// decode reads r's JSON body into v, which keeps its values when the body is empty; an unknown member is refused.
func decode(r *http.Request, v any) error {
	body, err := io.ReadAll(http.MaxBytesReader(nil, r.Body, maxRequestBytes))
	if err != nil {
		return utils.Invalidf("read request: %w", err)
	}
	if len(body) == 0 {
		return nil
	}
	if err := json.Unmarshal(body, v, json.RejectUnknownMembers(true)); err != nil {
		return utils.Invalidf("decode request: %w", err)
	}
	return nil
}
