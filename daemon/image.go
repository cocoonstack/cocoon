package daemon

import (
	"context"
	"errors"
	"net/http"

	"github.com/cocoonstack/cocoon/api"
	"github.com/cocoonstack/cocoon/images"
	"github.com/cocoonstack/cocoon/progress"
	"github.com/cocoonstack/cocoon/types"
)

type pullBody struct {
	Ref   string `json:"ref"`
	Force bool   `json:"force"`
}

type imagesResponse struct {
	Images []*types.Image `json:"images"`
}

// listImages with ?ref= returns the image the reference names, or none.
func (v verbs) listImages(ctx context.Context, r *http.Request) (any, error) {
	ref := r.URL.Query().Get("ref")
	if ref == "" {
		imgs, err := api.ListImages(ctx, v.conf)
		return imagesResponse{Images: imgs}, err
	}
	img, err := api.InspectImage(ctx, v.conf, ref)
	switch {
	case errors.Is(err, images.ErrNotFound):
		return imagesResponse{}, nil
	case err != nil:
		return nil, err
	}
	return imagesResponse{Images: []*types.Image{img}}, nil
}

func (v verbs) inspectImage(ctx context.Context, r *http.Request) (any, error) {
	return api.ImageByID(ctx, v.conf, r.PathValue("id"))
}

func (v verbs) pullImage(ctx context.Context, r *http.Request) (any, error) {
	var body pullBody
	if err := decode(r, &body); err != nil {
		return nil, err
	}
	return api.PullImage(ctx, v.conf, body.Ref, body.Force, progress.Nop)
}
