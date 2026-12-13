// Package format adapts format-specific functions to the shared codec
// interface and holds helpers shared by the formats of this module.
package format

import (
	"errors"

	"github.com/luminyra/codec"
)

type format struct {
	contentType string
	marshal     func(any) ([]byte, error)
	unmarshal   func([]byte, any) error
}

// New returns a codec that delegates to marshal and unmarshal.
func New(contentType string, marshal func(any) ([]byte, error), unmarshal func([]byte, any) error) codec.Codec {
	return &format{contentType, marshal, unmarshal}
}

func (f format) ContentType() string                { return f.contentType }
func (f format) Marshal(v any) ([]byte, error)      { return f.marshal(v) }
func (f format) Unmarshal(data []byte, v any) error { return f.unmarshal(data, v) }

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
