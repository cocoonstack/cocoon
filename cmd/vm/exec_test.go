package vm

import (
	"maps"
	"strings"
	"testing"
)

func TestParseExecEnv(t *testing.T) {
	tests := []struct {
		name    string
		pairs   []string
		want    map[string]string
		wantErr string
	}{
		{name: "empty", pairs: nil, want: nil},
		{name: "single", pairs: []string{"FOO=bar"}, want: map[string]string{"FOO": "bar"}},
		{name: "multi", pairs: []string{"A=1", "B=2"}, want: map[string]string{"A": "1", "B": "2"}},
		{name: "value with =", pairs: []string{"URL=https://x?a=1"}, want: map[string]string{"URL": "https://x?a=1"}},
		{name: "empty value allowed", pairs: []string{"K="}, want: map[string]string{"K": ""}},
		{name: "missing =", pairs: []string{"FOO"}, wantErr: "must be KEY=VALUE"},
		{name: "empty key", pairs: []string{"=v"}, wantErr: "must be KEY=VALUE"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := parseExecEnv(tt.pairs)
			if tt.wantErr != "" {
				if err == nil || !strings.Contains(err.Error(), tt.wantErr) {
					t.Fatalf("got err=%v, want contains %q", err, tt.wantErr)
				}
				return
			}
			if err != nil {
				t.Fatalf("unexpected err: %v", err)
			}
			if !maps.Equal(got, tt.want) {
				t.Fatalf("got %v, want %v", got, tt.want)
			}
		})
	}
}
