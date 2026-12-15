package oci

import (
	"errors"
	"testing"

	"github.com/cocoonstack/cocoon/images"
	metajson "github.com/cocoonstack/cocoon/meta/json"
	"github.com/cocoonstack/cocoon/types"
)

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
