package netresize

import (
	"errors"
	"testing"

	"github.com/cocoonstack/cocoon/utils"
)

func TestSpecNormalizeRefusalIsInvalid(t *testing.T) {
	if err := (&Spec{Target: 0}).Normalize(); err != nil {
		t.Fatalf("Normalize(0) = %v, want nil", err)
	}
	if err := (&Spec{Target: -1}).Normalize(); !errors.Is(err, utils.ErrInvalid) {
		t.Fatalf("got %v, want ErrInvalid", err)
	}
}
