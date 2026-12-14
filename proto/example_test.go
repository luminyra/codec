package proto_test

import (
	"fmt"
	"log"

	"github.com/luminyra/codec/proto"
	"google.golang.org/protobuf/types/known/wrapperspb"
)

// ExampleCodec round-trips a protobuf message in the binary format.
func ExampleCodec() {
	data, err := proto.Codec.Marshal(wrapperspb.String("hello"))
	if err != nil {
		log.Fatal(err)
	}
	var v wrapperspb.StringValue
	if err := proto.Codec.Unmarshal(data, &v); err != nil {
		log.Fatal(err)
	}
	fmt.Println(proto.Codec.ContentType(), v.Value)
	// Output: application/x-protobuf hello
}

// ExampleJSON encodes a protobuf message as protobuf JSON.
func ExampleJSON() {
	data, err := proto.JSON.Marshal(wrapperspb.String("hello"))
	if err != nil {
		log.Fatal(err)
	}
	fmt.Println(string(data))
	// Output: "hello"
}
