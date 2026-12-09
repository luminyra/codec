// Package proto encodes and decodes Protocol Buffers messages in binary and JSON.
package proto

import (
	"fmt"
	"reflect"

	"github.com/luminyra/codec"
	"github.com/luminyra/codec/internal/format"
	"google.golang.org/protobuf/encoding/protojson"
	"google.golang.org/protobuf/proto"
)

// Codec uses the Protobuf binary wire format and preserves unknown fields.
var Codec codec.Codec = messageFormat("application/x-protobuf", proto.Marshal, proto.Unmarshal)

// JSON uses the Protobuf JSON mapping and ignores unknown fields when decoding.
var JSON codec.Codec = messageFormat("application/x-protobuf+json", protojson.Marshal, protojson.UnmarshalOptions{DiscardUnknown: true}.Unmarshal)

func messageFormat(contentType string, encode func(proto.Message) ([]byte, error), decode func([]byte, proto.Message) error) codec.Codec {
	return format.New(contentType, func(v any) ([]byte, error) {
		m, err := message(v)
		if err != nil {
			return nil, err
		}
		return encode(m)
	}, func(data []byte, v any) error {
		m, err := message(v)
		if err != nil {
			return err
		}
		return decode(data, m)
	})
}

func message(v any) (proto.Message, error) {
	m, ok := v.(proto.Message)
	if !ok || (reflect.ValueOf(m).Kind() == reflect.Pointer && reflect.ValueOf(m).IsNil()) {
		return nil, fmt.Errorf("proto: expected a non-nil message, got %T: %w", v, codec.ErrUnsupportedType)
	}
	return m, nil
}
