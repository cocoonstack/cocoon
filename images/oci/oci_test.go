package oci

import (
	"errors"
	"strings"
	"testing"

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
