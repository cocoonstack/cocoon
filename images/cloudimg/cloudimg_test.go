package cloudimg

import (
	"errors"
	"testing"

	"github.com/cocoonstack/cocoon/images"
	"github.com/cocoonstack/cocoon/types"
)

func TestConfigMarksAnUnknownImageOnAHostWithoutFirmware(t *testing.T) {
	c := newImportTestBackend(t)
	_, _, err := c.Config(t.Context(), &types.VMConfig{Name: "v", Image: "ghost"})
	if want := `image "ghost" not found for VM v`; !errors.Is(err, images.ErrNotFound) || err.Error() != want {
		t.Fatalf("Config = %v, want ErrNotFound with %q", err, want)
	}
}
