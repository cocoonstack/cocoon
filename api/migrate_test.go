package api

import (
	"strings"
	"testing"

	"github.com/cocoonstack/cocoon/config"
)

func TestReceiveVMRejectsABadIDBeforeReadingTheSeries(t *testing.T) {
	_, err := ReceiveVM(t.Context(), &config.Config{}, CloneRequest{FromDir: "/no/such/series", ID: "nope"})
	if err == nil || !strings.Contains(err.Error(), `--id must have the shape of a generated VM ID, got "nope"`) {
		t.Fatalf("err = %v, want the --id rejection", err)
	}
}
