package utils

import (
	"testing"
)

func TestValidID(t *testing.T) {
	if !ValidID(GenerateID()) {
		t.Error("a generated ID is invalid")
	}
	for _, id := range []string{"", "short", "../../../../../../../etc/pw", "abcdefghijklmnopqrstuvwxyz", "AAAAAAAAAAAAAAAAAAAAAAAAA1"} {
		if ValidID(id) {
			t.Errorf("%q accepted", id)
		}
	}
}

func TestGenerateIDUniqueness(t *testing.T) {
	seen := make(map[string]struct{})
	for range 100 {
		id := GenerateID()
		if _, ok := seen[id]; ok {
			t.Fatalf("duplicate ID: %s", id)
		}
		seen[id] = struct{}{}
	}
}
