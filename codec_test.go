package codec_test

import (
	"bytes"
	"errors"
	"testing"
	"time"

	"github.com/luminyra/codec"
	"github.com/luminyra/codec/avro"
	"github.com/luminyra/codec/json"
	"github.com/luminyra/codec/msgpack"
	"github.com/luminyra/codec/parquet"
	"github.com/luminyra/codec/toml"
	"github.com/luminyra/codec/yaml"
	"github.com/luminyra/errs"
)

type media string

func (m media) ContentType() string       { return string(m) }
func (media) Marshal(any) ([]byte, error) { return nil, nil }
func (media) Unmarshal([]byte, any) error { return nil }

func TestRegistry(t *testing.T) {
	r, err := codec.NewRegistry(json.Lenient, yaml.Codec, toml.Codec)
	if err != nil {
		t.Fatal(err)
	}
	if got := r.Default(); got != json.Lenient {
		t.Fatalf("default codec = %v", got)
	}
	for _, typ := range []string{"application/json", "application/yaml", "application/toml"} {
		got, exists := r.Lookup(typ)
		if !exists || got.ContentType() != typ {
			t.Errorf("Lookup(%q) = %v, %v", typ, got, exists)
		}
	}
	c, ok := r.Lookup("Application/JSON; charset=UTF-8")
	if !ok || c.ContentType() != "application/json" {
		t.Fatalf("parameterized lookup = %v, %v", c, ok)
	}
	for _, typ := range []string{"", "application/unknown", "not a media type", "text"} {
		if _, ok := r.Lookup(typ); ok {
			t.Errorf("registered %q", typ)
		}
	}
	for _, list := range [][]codec.Codec{nil, {nil}, {media("text")}, {media("text/plain"), media("Text/Plain; CHARSET=utf-8")}, {json.Codec, json.Lenient}} {
		if _, err := codec.NewRegistry(list...); err == nil {
			t.Errorf("accepted invalid registry %v", list)
		}
	}
	code, ok := errs.Code.From(errors.Join(errors.New("encode"), codec.ErrUnsupportedType))
	if !ok || code != "CODEC_UNSUPPORTED_TYPE" {
		t.Errorf("unsupported type code = %q, %v", code, ok)
	}
}

func TestFormatCodecs(t *testing.T) {
	type order struct{ Timeout time.Duration }
	want := order{3 * time.Second}
	for _, c := range []codec.Codec{json.Codec, json.Lenient, yaml.Codec, toml.Codec} {
		data, err := c.Marshal(want)
		if err != nil {
			t.Fatal(err)
		}
		var got order
		if err := c.Unmarshal(data, &got); err != nil || got != want {
			t.Fatalf("%s round trip = %v, %v", c.ContentType(), got, err)
		}
	}
	input := []byte(`{"Timeout":"30s","added":{"nested":1}}`)
	var got order
	if err := json.Codec.Unmarshal(input, &got); err == nil {
		t.Fatal("strict JSON accepted an unknown field")
	}
	if err := json.Lenient.Unmarshal(input, &got); err != nil || got.Timeout != 30*time.Second {
		t.Fatalf("lenient JSON = %v, %v", got, err)
	}
	encoded, err := json.Lenient.Marshal(got)
	if err != nil || string(encoded) != `{"Timeout":"30s"}` {
		t.Fatalf("lenient encoding = %s, %v", encoded, err)
	}
	strict, err := json.Marshal(got)
	if err != nil || !bytes.Equal(encoded, strict) {
		t.Fatalf("strict encoding = %s, %v", strict, err)
	}
}

// Every format reports a Go type it cannot hold, or a decoding target that is
// not a non-nil pointer, with ErrUnsupportedType, and input it cannot decode
// with ErrMalformed, so callers can tell programming errors from bad data.
func TestErrorClasses(t *testing.T) {
	type order struct{ ID int }
	recordSchema, err := avro.New(avro.Config{Schema: `{"type":"record","name":"order","fields":[{"name":"ID","type":"long"}]}`})
	if err != nil {
		t.Fatal(err)
	}
	for _, c := range []codec.Codec{json.Codec, json.Lenient, toml.Codec, yaml.Codec, msgpack.Codec, recordSchema, parquet.Codec} {
		name := c.ContentType()
		good := any(order{1})
		if c == parquet.Codec {
			good = []order{{1}}
		}
		data, err := c.Marshal(good)
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		if _, err := c.Marshal(struct{ ID chan int }{}); !errors.Is(err, codec.ErrUnsupportedType) {
			t.Errorf("%s: Marshal of a channel = %v", name, err)
		}
		var channel any = &struct{ ID chan int }{}
		if c == parquet.Codec {
			channel = &[]struct{ ID chan int }{}
		}
		for _, target := range []any{nil, order{}, (*order)(nil), channel} {
			if err := c.Unmarshal(data, target); !errors.Is(err, codec.ErrUnsupportedType) || errors.Is(err, codec.ErrMalformed) {
				t.Errorf("%s: Unmarshal into %#v = %v", name, target, err)
			}
		}
		for _, bad := range [][]byte{data[:len(data)/2], append(bytes.Clone(data), 0xc1, '"')} {
			var target any = new(order)
			if c == parquet.Codec {
				target = new([]order)
			}
			err := c.Unmarshal(bad, target)
			if !errors.Is(err, codec.ErrMalformed) || errors.Is(err, codec.ErrUnsupportedType) {
				t.Errorf("%s: Unmarshal(%q) = %v", name, bad, err)
			}
			if code, _ := errs.Code.From(err); code != "CODEC_MALFORMED" {
				t.Errorf("%s: code %q", name, code)
			}
		}
	}
}
