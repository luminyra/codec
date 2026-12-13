package proto_test

import (
	"bytes"
	"errors"
	"strings"
	"testing"

	"github.com/luminyra/codec"
	"github.com/luminyra/codec/json"
	pbcodec "github.com/luminyra/codec/proto"
	"google.golang.org/protobuf/encoding/protowire"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/types/descriptorpb"
)

func TestBinaryPreservesUnknownFields(t *testing.T) {
	t.Parallel()
	const name = "orders.proto"
	known := protowire.AppendString(protowire.AppendTag(nil, 1, protowire.BytesType), name)
	unknown := protowire.AppendVarint(protowire.AppendTag(nil, 10000, protowire.VarintType), 42)
	data := append(bytes.Clone(known), unknown...)
	var message descriptorpb.FileDescriptorProto
	if err := pbcodec.Codec.Unmarshal(data, &message); err != nil {
		t.Fatal(err)
	}
	if message.GetName() != name || !bytes.Equal(message.ProtoReflect().GetUnknown(), unknown) {
		t.Fatalf("decoded name %q, unknown fields %x", message.GetName(), message.ProtoReflect().GetUnknown())
	}
	roundTrip, err := pbcodec.Codec.Marshal(&message)
	if err != nil || !bytes.Equal(roundTrip, data) {
		t.Fatalf("Marshal = %x, %v; want %x", roundTrip, err, data)
	}
}

func TestJSONIgnoresUnknownFields(t *testing.T) {
	t.Parallel()
	var message descriptorpb.FileDescriptorProto
	const name = "orders.proto"
	if err := pbcodec.JSON.Unmarshal([]byte(`{"name":"orders.proto","newField":[42]}`), &message); err != nil {
		t.Fatal(err)
	}
	if !proto.Equal(&message, &descriptorpb.FileDescriptorProto{Name: proto.String(name)}) {
		t.Fatalf("decoded message = %v", &message)
	}
	out, err := pbcodec.JSON.Marshal(&message)
	if err != nil || string(out) != `{"name":"orders.proto"}` {
		t.Fatalf("Marshal = %s, %v", out, err)
	}
}

func TestRegistryAndErrors(t *testing.T) {
	t.Parallel()
	registry, err := codec.NewRegistry(pbcodec.Codec, pbcodec.JSON, json.Lenient)
	if err != nil {
		t.Fatal(err)
	}
	for mediaType, c := range map[string]codec.Codec{
		"application/x-protobuf":      pbcodec.Codec,
		"application/x-protobuf+json": pbcodec.JSON,
	} {
		if got, ok := registry.Lookup(mediaType); !ok || got != c {
			t.Fatalf("Lookup(%q) = %v, %t", mediaType, got, ok)
		}
		for _, unsupported := range []any{nil, struct{}{}, (*descriptorpb.FileDescriptorProto)(nil)} {
			if _, err := c.Marshal(unsupported); !errors.Is(err, codec.ErrUnsupportedType) {
				t.Errorf("%s Marshal(%T) = %v", mediaType, unsupported, err)
			}
			if err := c.Unmarshal(nil, unsupported); !errors.Is(err, codec.ErrUnsupportedType) {
				t.Errorf("%s Unmarshal(%T) = %v", mediaType, unsupported, err)
			}
		}
		if err := c.Unmarshal([]byte{0xff}, new(descriptorpb.FileDescriptorProto)); !errors.Is(err, codec.ErrMalformed) || errors.Is(err, codec.ErrUnsupportedType) || !strings.HasPrefix(err.Error(), "proto") {
			t.Errorf("%s malformed wire error = %v", mediaType, err)
		}
	}
}
