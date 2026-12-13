// Package format holds helpers shared by the formats of this module.
package format

import (
	"errors"

	"github.com/luminyra/codec"
)

// Malformed classifies a decoding error as caused by the input, so it matches
// [codec.ErrMalformed] while keeping its message and chain. It returns nil
// for nil, and err itself when err already matches codec.ErrMalformed or
// [codec.ErrUnsupportedType].
func Malformed(err error) error {
	if err == nil || errors.Is(err, codec.ErrMalformed) || errors.Is(err, codec.ErrUnsupportedType) {
		return err
	}
	return &malformed{err}
}

type malformed struct{ err error }

func (m *malformed) Error() string   { return m.err.Error() }
func (m *malformed) Unwrap() []error { return []error{m.err, codec.ErrMalformed} }
