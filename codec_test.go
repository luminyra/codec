package codec_test

import (
	"bytes"
	"errors"
	"testing"
	"time"

	"github.com/luminyra/codec"
	"github.com/luminyra/codec/json"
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
