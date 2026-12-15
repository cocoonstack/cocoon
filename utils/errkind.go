package utils

import (
	"errors"
	"fmt"
)

// ErrInvalid marks a request refused for its own values: a retry of the same request fails the same way.
var ErrInvalid = errors.New("invalid request")

// WithKind adds kind to err's chain for errors.Is; the message stays err's.
func WithKind(kind, err error) error {
	return &kindError{kind: kind, err: err}
}

// Invalidf is fmt.Errorf with ErrInvalid in the chain.
func Invalidf(format string, args ...any) error {
	return WithKind(ErrInvalid, fmt.Errorf(format, args...))
}

type kindError struct {
	kind error
	err  error
}

func (e *kindError) Error() string   { return e.err.Error() }
func (e *kindError) Unwrap() []error { return []error{e.err, e.kind} }
