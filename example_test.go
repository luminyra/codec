package codec_test

import (
	"fmt"
	"time"

	"github.com/luminyra/codec"
	"github.com/luminyra/codec/json"
	"github.com/luminyra/codec/toml"
)

func ExampleNewRegistry() {
	formats, err := codec.NewRegistry(json.Lenient, toml.Codec)
	if err != nil {
		panic(err)
	}
	eventCodec, ok := formats.Lookup("Application/JSON; charset=utf-8")
	if !ok {
		panic("unknown event format")
	}
	var order struct {
		Timeout time.Duration `json:"timeout"`
	}
	err = eventCodec.Unmarshal([]byte(`{"timeout":"30s","revision":2}`), &order)
	if err != nil {
		panic(err)
	}
	fmt.Println(formats.Default().ContentType(), order.Timeout)
	// Output: application/json 30s
}
