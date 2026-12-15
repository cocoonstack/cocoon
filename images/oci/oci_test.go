package oci

import (
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/google/go-containerregistry/pkg/registry"

	"github.com/cocoonstack/cocoon/images"
	metajson "github.com/cocoonstack/cocoon/meta/json"
	"github.com/cocoonstack/cocoon/types"
	"github.com/cocoonstack/cocoon/utils"
)

func TestFetchImageRefusesAReferenceThatDoesNotParse(t *testing.T) {
	_, _, _, err := fetchImage(t.Context(), "Bad::Ref")
	if !errors.Is(err, utils.ErrInvalid) || !strings.Contains(err.Error(), `invalid image reference "Bad::Ref"`) {
		t.Fatalf("fetchImage = %v, want ErrInvalid naming the reference", err)
	}
}

func TestFetchImageMarksAnImageTheRegistryDoesNotHave(t *testing.T) {
	tests := []struct {
		name    string
		handler http.Handler
		want    bool
	}{
		{"a tag the registry does not have", registry.New(), true},
		{"a registry that refuses", http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusForbidden) }), false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			server := httptest.NewServer(tt.handler)
			t.Cleanup(server.Close)
			_, _, _, err := fetchImage(t.Context(), strings.TrimPrefix(server.URL, "http://")+"/vessel/ubuntu:missing")
			if err == nil || errors.Is(err, images.ErrNotFound) != tt.want {
				t.Fatalf("fetchImage = %v, want an error that is ErrNotFound: %v", err, tt.want)
			}
		})
	}
}

func TestConfigMarksAnUnknownImage(t *testing.T) {
	root := t.TempDir()
	cfg := NewConfig(root, 1)
	if err := cfg.EnsureDirs(); err != nil {
		t.Fatal(err)
	}
	store, err := metajson.Open(metajson.Namespace{
		Name: NamespaceName, FilePath: cfg.IndexFile(), LockPath: cfg.IndexLock(),
		Codec: metajson.TableCodec{Specs: []metajson.TableSpec{{Key: "images", Table: images.TableRecords}}},
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = store.Close() })
	o, err := New(t.Context(), root, 1, store)
	if err != nil {
		t.Fatal(err)
	}
	_, _, err = o.Config(t.Context(), &types.VMConfig{Name: "v", Image: "ghost"})
	if want := `image "ghost" not found for VM v`; !errors.Is(err, images.ErrNotFound) || err.Error() != want {
		t.Fatalf("Config = %v, want ErrNotFound with %q", err, want)
	}
}
