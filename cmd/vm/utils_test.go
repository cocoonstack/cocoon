package vm

import (
	"testing"

	"github.com/spf13/cobra"
)

func vmSubcommand(t *testing.T, h Handler, name string, args ...string) *cobra.Command {
	t.Helper()
	sub, _, err := Command(h).Find([]string{name})
	if err != nil {
		t.Fatalf("find %s: %v", name, err)
	}
	if err := sub.ParseFlags(args); err != nil {
		t.Fatalf("parse %v: %v", args, err)
	}
	return sub
}
