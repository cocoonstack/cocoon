package daemon

import (
	"cmp"
	"context"
	"errors"
	"net/http"
	"strconv"
	"time"

	"github.com/cocoonstack/cocoon/api"
	"github.com/cocoonstack/cocoon/extend/balloon"
	"github.com/cocoonstack/cocoon/extend/disk"
	"github.com/cocoonstack/cocoon/extend/fs"
	"github.com/cocoonstack/cocoon/extend/vfio"
	"github.com/cocoonstack/cocoon/hypervisor"
	"github.com/cocoonstack/cocoon/utils"
)

type createBody struct {
	api.CreateRequest
	Start bool `json:"start"`
}

type stopBody struct {
	TimeoutSeconds int  `json:"timeout_seconds"`
	Force          bool `json:"force"`
	NoEscalate     bool `json:"no_escalate"`
}

type diskBody struct {
	disk.Spec
	FromSnapshot string `json:"from_snapshot"`
}

type balloonBody struct {
	Target string `json:"target"`
}

type cgroupBody struct {
	CPUWeight *int `json:"cpu_weight"`
}

type netBody struct {
	NICs *int `json:"nics"`
}

type vmViewsResponse struct {
	VMs []api.VMView `json:"vms"`
}

func (v verbs) listVMs(ctx context.Context, r *http.Request) (any, error) {
	if view := r.URL.Query().Get("view"); view != "full" {
		return nil, utils.Invalidf("view must be full or absent, got %q", view)
	}
	list, err := api.VMLister(ctx, v.conf)
	if err != nil {
		return nil, err
	}
	vms, err := list(ctx)
	if err != nil {
		return nil, err
	}
	return vmViewsResponse{VMs: api.VMViews(vms)}, nil
}

func (v verbs) inspectVM(ctx context.Context, _ *http.Request, id string, _ struct{}) (any, error) {
	return api.InspectVM(ctx, v.conf, id)
}

func (v verbs) createVM(ctx context.Context, r *http.Request) (any, error) {
	body := createBody{CreateRequest: api.DefaultCreateRequest()}
	if err := decode(r, &body); err != nil {
		return nil, err
	}
	if body.Name == "" {
		return nil, utils.Invalidf("name is required")
	}
	if body.Start {
		return api.RunVM(ctx, v.conf, body.CreateRequest)
	}
	return api.CreateVM(ctx, v.conf, body.CreateRequest)
}

func (v verbs) deleteVM(ctx context.Context, r *http.Request, id string, _ struct{}) (any, error) {
	force, err := strconv.ParseBool(cmp.Or(r.URL.Query().Get("force"), "false"))
	if err != nil {
		return nil, utils.Invalidf("query force: %w", err)
	}
	_, err = api.DeleteVMs(ctx, v.conf, []string{id}, force)
	return nil, err
}

func (v verbs) startVM(ctx context.Context, _ *http.Request, id string, _ struct{}) (any, error) {
	if _, err := api.StartVMs(ctx, v.conf, []string{id}); err != nil {
		return nil, err
	}
	return api.InspectVM(ctx, v.conf, id)
}

func (v verbs) stopVM(ctx context.Context, _ *http.Request, id string, body stopBody) (any, error) {
	spec := hypervisor.StopSpec{Force: body.Force, NoEscalate: body.NoEscalate, Timeout: time.Duration(body.TimeoutSeconds) * time.Second}
	if _, err := api.StopVMs(ctx, v.conf, []string{id}, spec); err != nil {
		return nil, err
	}
	return api.InspectVM(ctx, v.conf, id)
}

func (v verbs) resizeVM(ctx context.Context, _ *http.Request, id string, spec hypervisor.ResizeSpec) (any, error) {
	_, vm, err := api.ResizeVM(ctx, v.conf, id, spec)
	return vm, err
}

func (v verbs) restoreVM(ctx context.Context, _ *http.Request, id string, req api.RestoreRequest) (any, error) {
	if req.Snapshot == "" {
		return nil, utils.Invalidf("snapshot is required")
	}
	if _, err := api.SnapshotByID(ctx, v.conf, req.Snapshot); err != nil {
		return nil, err
	}
	req.VM = id
	return api.RestoreVM(ctx, v.conf, req)
}

// reconcileStaleCreate answers a ref that names no VM, an ID prefix included, with outcome not-found, as the CLI does for an unknown VM.
func (v verbs) reconcileStaleCreate(ctx context.Context, r *http.Request) (any, error) {
	if err := decode(r, &struct{}{}); err != nil {
		return nil, err
	}
	id, err := api.ResolveVMID(ctx, v.conf, r.PathValue("vm"))
	if errors.Is(err, hypervisor.ErrNotFound) {
		return api.StaleCreateResult{Outcome: hypervisor.StaleCreateNotFound}, nil
	}
	if err != nil {
		return nil, err
	}
	return api.ReconcileStaleCreate(ctx, v.conf, id)
}

func (v verbs) attachFS(ctx context.Context, _ *http.Request, id string, spec fs.Spec) (any, error) {
	return api.AttachFS(ctx, v.conf, id, spec)
}

func (v verbs) detachFS(ctx context.Context, r *http.Request, id string, _ struct{}) (any, error) {
	_, err := api.DetachFS(ctx, v.conf, id, r.PathValue("tag"))
	return nil, err
}

func (v verbs) attachDisk(ctx context.Context, _ *http.Request, id string, body diskBody) (any, error) {
	if body.FromSnapshot == "" {
		return api.AttachDisk(ctx, v.conf, id, body.Spec)
	}
	if body.Spec != (disk.Spec{}) {
		return nil, utils.Invalidf("from_snapshot takes no path, name, readonly or direct_io")
	}
	if _, err := api.SnapshotByID(ctx, v.conf, body.FromSnapshot); err != nil {
		return nil, err
	}
	return api.AttachSnapshotDisk(ctx, v.conf, id, body.FromSnapshot, "")
}

func (v verbs) detachDisk(ctx context.Context, r *http.Request, id string, _ struct{}) (any, error) {
	_, err := api.DetachDisk(ctx, v.conf, id, r.PathValue("name"))
	return nil, err
}

func (v verbs) attachDevice(ctx context.Context, _ *http.Request, id string, spec vfio.Spec) (any, error) {
	return api.AttachDevice(ctx, v.conf, id, spec)
}

func (v verbs) detachDevice(ctx context.Context, r *http.Request, id string, _ struct{}) (any, error) {
	_, err := api.DetachDevice(ctx, v.conf, id, r.PathValue("id"))
	return nil, err
}

func (v verbs) balloonVM(ctx context.Context, _ *http.Request, id string, body balloonBody) (any, error) {
	spec, err := balloon.ParseSpec(body.Target)
	if err != nil {
		return nil, err
	}
	return api.BalloonVM(ctx, v.conf, id, spec)
}

func (v verbs) cgroupVM(ctx context.Context, _ *http.Request, id string, body cgroupBody) (any, error) {
	if body.CPUWeight == nil {
		return nil, utils.Invalidf("cpu_weight is required")
	}
	return api.SetCPUWeight(ctx, v.conf, id, *body.CPUWeight)
}

func (v verbs) netResizeVM(ctx context.Context, _ *http.Request, id string, body netBody) (any, error) {
	if body.NICs == nil {
		return nil, utils.Invalidf("nics is required")
	}
	return api.NetResizeVM(ctx, v.conf, id, *body.NICs)
}
