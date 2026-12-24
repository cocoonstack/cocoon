package others

import (
	"strings"
	"testing"
	"time"

	"github.com/spf13/cobra"

	"github.com/cocoonstack/cocoon/snapshot/localfile"
)

func TestParseSnapshotPolicyDefaults(t *testing.T) {
	p, err := parsePolicy(t)
	if err != nil {
		t.Fatalf("default flags: %v", err)
	}
	if p.Enabled {
		t.Errorf("Enabled should default false")
	}
}

func TestParseSnapshotPolicyNegativeRejected(t *testing.T) {
	cases := []struct {
		name string
		args []string
		want string
	}{
		{"negative keep", []string{"--snapshot", "--snapshot-keep=-1"}, "--snapshot-keep"},
		{"negative age", []string{"--snapshot", "--snapshot-age=-1h"}, "--snapshot-age"},
		{"negative size", []string{"--snapshot", "--snapshot-size=-100"}, "--snapshot-size"},
	}
	for _, tt := range cases {
		t.Run(tt.name, func(t *testing.T) {
			_, err := parsePolicy(t, tt.args...)
			if err == nil {
				t.Fatalf("expected error, got nil")
			}
			if !strings.Contains(err.Error(), tt.want) {
				t.Errorf("err %q should mention %s", err, tt.want)
			}
		})
	}
}

func TestParseSnapshotPolicySubFlagRequiresSnapshot(t *testing.T) {
	cases := [][]string{
		{"--snapshot-keep=5"},
		{"--snapshot-age=24h"},
		{"--snapshot-size=10GB"},
		{"--snapshot-dry-run"},
	}
	for _, args := range cases {
		t.Run(args[0], func(t *testing.T) {
			_, err := parsePolicy(t, args...)
			if err == nil || !strings.Contains(err.Error(), "requires --snapshot") {
				t.Errorf("want 'requires --snapshot' error, got %v", err)
			}
		})
	}
}

func TestParseSnapshotPolicyHappyPath(t *testing.T) {
	p, err := parsePolicy(t,
		"--snapshot",
		"--snapshot-keep=10",
		"--snapshot-age=720h",
		"--snapshot-size=100GB",
		"--snapshot-dry-run",
	)
	if err != nil {
		t.Fatalf("happy path: %v", err)
	}
	if !p.Enabled || !p.DryRun || p.KeepLast != 10 || p.MaxAge != 720*time.Hour || p.MaxSize != 100<<30 {
		t.Errorf("policy not populated: %+v", p)
	}
}

func parsePolicy(t *testing.T, args ...string) (localfile.EvictionPolicy, error) {
	t.Helper()
	cmd := gcCommand()
	if err := cmd.ParseFlags(args); err != nil {
		t.Fatal(err)
	}
	return parseSnapshotPolicy(cmd)
}

func gcCommand() *cobra.Command {
	return Commands(Handler{})[0]
}
