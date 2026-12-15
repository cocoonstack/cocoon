package api

import (
	"encoding/json/v2"
	"testing"
)

func TestAttachResultsInJSON(t *testing.T) {
	tests := []struct {
		name   string
		result any
		want   string
	}{
		{"fs attach", FSResult{ID: "i", Tag: "t", VM: "v"}, `{"id":"i","tag":"t","vm":"v"}`},
		{"fs detach", FSResult{Tag: "t", VM: "v"}, `{"tag":"t","vm":"v"}`},
		{"device attach", DeviceResult{ID: "i", PCI: "p", VM: "v"}, `{"id":"i","pci":"p","vm":"v"}`},
		{"device detach", DeviceResult{ID: "i", VM: "v"}, `{"id":"i","vm":"v"}`},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got, err := json.Marshal(tt.result); err != nil || string(got) != tt.want {
				t.Fatalf("Marshal = %s, %v; want %s", got, err, tt.want)
			}
		})
	}
}
