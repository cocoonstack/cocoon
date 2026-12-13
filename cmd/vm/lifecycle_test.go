package vm

import (
	"testing"
	"time"

	"github.com/spf13/cobra"

	"github.com/cocoonstack/cocoon/hypervisor"
)

func TestStopSpecFromFlags(t *testing.T) {
	tests := []struct {
		name    string
		force   bool
		timeout int
		want    hypervisor.StopSpec
	}{
		{"force", true, 0, hypervisor.StopSpec{Force: true}},
		{"force keeps the timeout it was given", true, 10, hypervisor.StopSpec{Force: true, Timeout: 10 * time.Second}},
		{"timeout applies", false, 10, hypervisor.StopSpec{Timeout: 10 * time.Second}},
		{"defaults leave both unset", false, 0, hypervisor.StopSpec{}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			cmd := &cobra.Command{}
			cmd.Flags().Bool("force", tt.force, "")
			cmd.Flags().Int("timeout", tt.timeout, "")
			if got := stopSpecFromFlags(cmd); got != tt.want {
				t.Errorf("stopSpecFromFlags = %+v, want %+v", got, tt.want)
			}
		})
	}
}
