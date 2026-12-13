// Package proto encodes and decodes Protocol Buffers messages in binary and JSON.
package proto

import (
	"fmt"
	"reflect"

	"github.com/luminyra/codec"
	"google.golang.org/protobuf/encoding/protojson"
	"google.golang.org/protobuf/proto"
)

// Codec uses the Protobuf binary wire format and preserves unknown fields.
// Decoding errors match [codec.ErrMalformed], except for a target that is not
// a non-nil message, which matches [codec.ErrUnsupportedType].
var Codec = adapt("application/x-protobuf", proto.Marshal, proto.Unmarshal)

// JSON uses the Protobuf JSON mapping and ignores unknown fields when decoding.
// Its errors match the same sentinels as those of Codec.
var JSON = adapt("application/x-protobuf+json", protojson.Marshal, protojson.UnmarshalOptions{DiscardUnknown: true}.Unmarshal)

// adapt wraps Protobuf functions as a codec.Codec that checks its argument is
// a message and classifies decoding errors.
func adapt(contentType string, encode func(proto.Message) ([]byte, error), decode func([]byte, proto.Message) error) codec.Codec {
	return codec.New(contentType,
		func(v any) ([]byte, error) {
			m, err := message(v)
			if err != nil {
				return nil, err
			}
			return encode(m)
		},
		func(data []byte, v any) error {
			m, err := message(v)
			if err != nil {
				return err
			}
			if err := decode(data, m); err != nil {
				return &malformed{err}
			}
			return nil
		})
}

func message(v any) (proto.Message, error) {
	m, ok := v.(proto.Message)
	if !ok || (reflect.ValueOf(m).Kind() == reflect.Pointer && reflect.ValueOf(m).IsNil()) {
		return nil, fmt.Errorf("proto: expected a non-nil message, got %T: %w", v, codec.ErrUnsupportedType)
	}
	return m, nil
}

// malformed marks a decoding error as invalid input, keeping its message.
type malformed struct{ err error }

func (m *malformed) Error() string   { return m.err.Error() }
func (m *malformed) Unwrap() []error { return []error{m.err, codec.ErrMalformed} }
