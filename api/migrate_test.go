package api

import (
	"errors"
	"strings"
	"testing"

	"github.com/cocoonstack/cocoon/config"
	"github.com/cocoonstack/cocoon/utils"
)

func TestReceiveVMRejectsABadIDBeforeReadingTheSeries(t *testing.T) {
	_, err := ReceiveVM(t.Context(), &config.Config{}, CloneRequest{FromDir: "/no/such/series", ID: "nope"})
	if !errors.Is(err, utils.ErrInvalid) || !strings.Contains(err.Error(), `--id must have the shape of a generated VM ID, got "nope"`) {
		t.Fatalf("err = %v, want the --id rejection", err)
	}
}
