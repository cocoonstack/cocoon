package daemon

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"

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

func TestErrorStatusFollowsTheSentinel(t *testing.T) {
	tests := []struct {
		err  error
		want int
	}{
		{meta.ErrBusy, http.StatusServiceUnavailable},
		{meta.ErrNoSpace, http.StatusInsufficientStorage},
		{utils.ErrInvalid, http.StatusBadRequest},
		{fs.ErrUnsupportedBackend, http.StatusBadRequest},
		{vfio.ErrUnsupportedBackend, http.StatusBadRequest},
		{disk.ErrUnsupportedBackend, http.StatusBadRequest},
		{netresize.ErrUnsupportedBackend, http.StatusBadRequest},
		{balloon.ErrUnsupported, http.StatusBadRequest},
		{hypervisor.ErrNotFound, http.StatusNotFound},
		{snapshot.ErrNotFound, http.StatusNotFound},
		{images.ErrNotFound, http.StatusNotFound},
		{hypervisor.ErrNotAttached, http.StatusNotFound},
		{localfile.ErrTombstoned, http.StatusNotFound},
		{hypervisor.ErrExists, http.StatusConflict},
		{snapshot.ErrExists, http.StatusConflict},
		{hypervisor.ErrAttachConflict, http.StatusConflict},
		{snapshot.ErrInUse, http.StatusConflict},
		{hypervisor.ErrHotAttached, http.StatusConflict},
		{hypervisor.ErrEjectPending, http.StatusConflict},
		{hypervisor.ErrAmbiguous, http.StatusConflict},
		{images.ErrAmbiguous, http.StatusConflict},
		{hypervisor.ErrStateConflict, http.StatusConflict},
		{hypervisor.ErrNotRunning, http.StatusConflict},
		{meta.ErrConflict, http.StatusConflict},
		{errors.New("qemu-img failed"), http.StatusInternalServerError},
	}
	for _, tt := range tests {
		t.Run(tt.err.Error(), func(t *testing.T) {
			wrapped := utils.WithKind(tt.err, fmt.Errorf("vm x: %w", errors.New("refused")))
			if got := errorStatus(wrapped); got != tt.want {
				t.Fatalf("errorStatus = %d, want %d", got, tt.want)
			}
		})
	}
}

func TestBusyAnswersRetryAfter(t *testing.T) {
	rec := httptest.NewRecorder()
	respond(rec, http.StatusOK, nil, meta.ErrBusy)
	if rec.Code != http.StatusServiceUnavailable || rec.Header().Get("Retry-After") != busyRetryAfter || rec.Body.String() != "{\"error\":\"store busy\"}\n" {
		t.Fatalf("respond = %d %q %q", rec.Code, rec.Header().Get("Retry-After"), rec.Body.String())
	}
}

func TestWriteOutlivesItsRequest(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	h := writeVerb(http.StatusNoContent, func(opCtx context.Context, _ *http.Request) (any, error) {
		cancel()
		return nil, opCtx.Err()
	})
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequestWithContext(ctx, http.MethodPost, "/v1/vms", nil))
	if rec.Code != http.StatusNoContent {
		t.Fatalf("status = %d %s, want the write to run past its request's end", rec.Code, rec.Body.String())
	}
}
