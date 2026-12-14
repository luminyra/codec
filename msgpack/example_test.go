package msgpack_test

import (
	"fmt"
	"log"

	"github.com/luminyra/codec/msgpack"
)

// ExampleCodec round-trips a value in the MessagePack format.
func ExampleCodec() {
	data, err := msgpack.Codec.Marshal(map[string]int{"answer": 42})
	if err != nil {
		log.Fatal(err)
	}
	var v map[string]int
	if err := msgpack.Codec.Unmarshal(data, &v); err != nil {
		log.Fatal(err)
	}
	fmt.Println(msgpack.Codec.ContentType(), v["answer"])
	// Output: application/vnd.msgpack 42
}
