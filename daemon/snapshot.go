package daemon

import (
	"context"
	"net/http"
	"slices"

	"github.com/cocoonstack/cocoon/api"
	"github.com/cocoonstack/cocoon/config"
	"github.com/cocoonstack/cocoon/types"
	"github.com/cocoonstack/cocoon/utils"
)

type snapshotBody struct {
	Name        string `json:"name"`
	Description string `json:"description"`
}

type snapshotsResponse struct {
	Snapshots []*types.Snapshot `json:"snapshots"`
}

func (v verbs) listSnapshots(ctx context.Context, r *http.Request) (any, error) {
	vmRef, name := r.URL.Query().Get("vm"), r.URL.Query().Get("name")
	if vmRef != "" {
		var err error
		if vmRef, err = api.ResolveVMID(ctx, v.conf, vmRef); err != nil {
			return nil, err
		}
	}
	snaps, err := api.ListSnapshots(ctx, v.conf, vmRef)
	if err != nil {
		return nil, err
	}
	if name != "" {
		snaps = slices.DeleteFunc(snaps, func(s *types.Snapshot) bool { return s.Name != name })
	}
	return snapshotsResponse{Snapshots: snaps}, nil
}

func (v verbs) inspectSnapshot(ctx context.Context, r *http.Request) (any, error) {
	return api.SnapshotByID(ctx, v.conf, r.PathValue("id"))
}

func (v verbs) cloneVM(ctx context.Context, r *http.Request) (any, error) {
	var req api.CloneRequest
	if err := decode(r, &req); err != nil {
		return nil, err
	}
	if req.Name == "" {
		return nil, utils.Invalidf("name is required")
	}
	req.Snapshot = r.PathValue("id")
	if _, err := api.SnapshotByID(ctx, v.conf, req.Snapshot); err != nil {
		return nil, err
	}
	return api.CloneVM(ctx, v.conf, req)
}

// capture makes snapshot save or hibernate a verb on {vm} that answers with the saved snapshot.
func (v verbs) capture(fn func(ctx context.Context, conf *config.Config, vmRef, name, description string) (string, error)) func(context.Context, *http.Request, string, snapshotBody) (any, error) {
	return func(ctx context.Context, _ *http.Request, id string, body snapshotBody) (any, error) {
		if body.Name == "" {
			return nil, utils.Invalidf("name is required")
		}
		snapID, err := fn(ctx, v.conf, id, body.Name, body.Description)
		if err != nil {
			return nil, err
		}
		return api.SavedSnapshot(ctx, v.conf, snapID)
	}
}
