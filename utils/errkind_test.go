package utils

import (
	"errors"
	"fmt"
	"io/fs"
	"testing"
)

func TestWithKind(t *testing.T) {
	kind := errors.New("kind")
	other := errors.New("other")
	cause := fmt.Errorf("open x: %w", fs.ErrNotExist)
	err := WithKind(kind, cause)

	if got := err.Error(); got != cause.Error() {
		t.Errorf("message = %q, want the cause's %q", got, cause.Error())
	}
	if !errors.Is(err, kind) || !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("errors.Is: kind %v, cause chain %v, want both", errors.Is(err, kind), errors.Is(err, fs.ErrNotExist))
	}
	if errors.Is(err, other) {
		t.Error("errors.Is matched an unrelated sentinel")
	}
	wrapped := errors.Join(fmt.Errorf("item a: %w", err), other)
	if !errors.Is(wrapped, kind) {
		t.Error("the kind was lost under %w and errors.Join")
	}
}

func TestInvalidf(t *testing.T) {
	inner := errors.New("inner")
	err := Invalidf("a %d: %w", 1, inner)

	if got, want := err.Error(), fmt.Errorf("a %d: %w", 1, inner).Error(); got != want {
		t.Errorf("message = %q, want %q", got, want)
	}
	if !errors.Is(err, ErrInvalid) {
		t.Error("errors.Is(err, ErrInvalid) = false, want true")
	}
	if !errors.Is(err, inner) {
		t.Error("errors.Is(err, inner) = false, want true")
	}
	if errors.Is(fmt.Errorf("x"), ErrInvalid) {
		t.Error("an untagged error matched ErrInvalid")
	}
}
