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

func ExampleDecode() {
	type Order struct {
		ID int `json:"id"`
	}
	order, err := codec.Decode[*Order](json.Codec, []byte(`{"id":42}`))
	if err != nil {
		panic(err)
	}
	fmt.Println(order.ID)
	// Output: 42
}

func ExampleNew() {
	plain := codec.New("text/plain",
		func(v any) ([]byte, error) { return []byte(fmt.Sprint(v)), nil },
		func(data []byte, v any) error {
			s, ok := v.(*string)
			if !ok {
				return fmt.Errorf("text: expected *string, got %T: %w", v, codec.ErrUnsupportedType)
			}
			*s = string(data)
			return nil
		})
	text, err := codec.Decode[string](plain, []byte("hello"))
	if err != nil {
		panic(err)
	}
	fmt.Println(plain.ContentType(), text)
	// Output: text/plain hello
}
