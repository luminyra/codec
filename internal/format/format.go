// Package format adapts format-specific functions to the shared codec interface.
package format

import "github.com/luminyra/codec"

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
