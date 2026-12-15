package msgpack

import (
	"bytes"
	"encoding/hex"
	"errors"
	"math"
	"reflect"
	"testing"
	"time"

	"github.com/luminyra/codec"
)

func TestRejectMalformedData(t *testing.T) {
	for _, data := range [][]byte{
		nil, {0, 1}, {0xc1}, {0xc4}, {0xc5, 0}, {0xc6, 0, 0, 0, 2, 1},
		{0xc7, 1}, {0xc7, 1, 0}, {0xd4, 0xff, 1}, {0xd7, 0xff, 0xff, 0xff, 0xff, 0xff, 0, 0, 0, 0},
		{0xdf, 0xff, 0xff, 0xff, 0xff}, {0x91, 0xc1}, {0x81, 0xc1, 0}, {0x81, 0, 0xc1},
		{0xdd, 0xff, 0xff, 0xff, 0xff}, {0x90, 0x91}, append(bytes.Repeat([]byte{0x91}, maxDepth+1), 0),
	} {
		if err := Unmarshal(data, new(any)); !errors.Is(err, codec.ErrMalformed) || errors.Is(err, codec.ErrUnsupportedType) {
			t.Fatalf("invalid data %x: %v", data, err)
		}
	}
}

func TestRejectInvalidDestination(t *testing.T) {
	for _, dst := range []any{nil, 42, (*any)(nil)} {
		if err := Unmarshal([]byte{1}, dst); !errors.Is(err, codec.ErrUnsupportedType) {
			t.Fatalf("%T: %v", dst, err)
		}
	}
	for _, tc := range []struct {
		wire string
		dst  any
	}{
		{"ccff", new(int8)}, {"ff", new(uint8)}, {"cb7fefffffffffffff", new(float32)},
		{"c2", new(string)}, {"a0", new(bool)}, {"90", new(int)}, {"90", new([1]int)},
		{"91c2", new([]int)}, {"80", new(int)}, {"8100c1", new(map[int]int)},
		{"81a0c0", new(map[int]int)}, {"81910000", new(map[any]any)}, {"8100a0", new(map[int]int)},
		{"81a149c2", new(struct{ I int })}, {"80", new(time.Time)}, {"a0", new(extension)},
	} {
		data, err := hex.DecodeString(tc.wire)
		if err != nil {
			t.Fatal(err)
		}
		if err := Unmarshal(data, tc.dst); !errors.Is(err, codec.ErrMalformed) {
			t.Fatalf("stored %s in %T: %v", tc.wire, tc.dst, err)
		}
	}
	for _, dst := range []any{new(chan int), new(struct{ F func() }), new(conflict)} {
		if err := Unmarshal([]byte{0x81, 0xa1, 'F', 1}, dst); !errors.Is(err, codec.ErrUnsupportedType) || errors.Is(err, codec.ErrMalformed) {
			t.Errorf("%T: %v", dst, err)
		}
	}
}

type conflict struct {
	One int `msgpack:"key"`
	Two int `msgpack:"key"`
}

func TestRejectInvalidValues(t *testing.T) {
	bad := make(chan int)
	for _, v := range []any{
		bad, []chan int{bad}, map[chan int]int{bad: 1}, map[int]chan int{0: bad},
		struct{ C chan int }{bad}, extension{-1, nil}, conflict{},
	} {
		if _, err := Marshal(v); err == nil {
			t.Fatalf("encoded %T", v)
		}
	}
	if err := Unmarshal([]byte{0x80}, new(conflict)); err == nil {
		t.Fatal("decoded conflicting field names")
	}
	var ref any
	ref = &ref
	if _, err := Marshal(ref); err == nil {
		t.Fatal("encoded cyclic pointer")
	}
	type recursive *recursive
	if err := Unmarshal([]byte{1}, new(recursive)); err == nil {
		t.Fatal("decoded a scalar into a recursive pointer type")
	}
}

func TestForwardOpaqueMaps(t *testing.T) {
	for _, wire := range []string{"829101a16191920001a162", "82a16101a16102"} {
		data, err := hex.DecodeString(wire)
		if err != nil {
			t.Fatal(err)
		}
		var v any
		if err := Unmarshal(data, &v); err != nil {
			t.Fatal(err)
		}
		encoded, err := Marshal(v)
		if err != nil || !bytes.Equal(encoded, data) {
			t.Fatalf("forward %x: %x, %v", data, encoded, err)
		}
	}
	var v []any
	if err := Unmarshal([]byte{0x91, 0x91, 0x81, 0xa1, 'a', 0}, &v); err != nil ||
		!reflect.DeepEqual(v, []any{[]any{map[string]any{"a": uint64(0)}}}) {
		t.Fatalf("generic map inside nested arrays: %#v, %v", v, err)
	}
}

func TestPromotedAndOptionalFields(t *testing.T) {
	type fields struct {
		Legacy int
		ID     int
	}
	type order struct {
		fields
		ID      *int
		Note    int      `msgpack:",omitempty"`
		Details struct{} `msgpack:",omitempty"`
		Tags    []string `msgpack:",omitempty"`
	}
	orderID := 7
	want := order{Legacy: 5, ID: &orderID}
	data, err := Marshal(want)
	if err != nil {
		t.Fatal(err)
	}
	var m map[string]any
	if err := Unmarshal(data, &m); err != nil || len(m) != 3 || m["Details"] == nil {
		t.Fatalf("promoted or omitted fields: %#v, %v", m, err)
	}
	var got order
	if err := Unmarshal(data, &got); err != nil || !reflect.DeepEqual(got, want) {
		t.Fatalf("got %#v, %v; want %#v", got, err, want)
	}
	if err := Unmarshal([]byte{0x81, 0, 5}, &got); err != nil {
		t.Fatalf("unknown non-string field: %v", err)
	}
}

type octets []byte

func (b *octets) MarshalBinary() ([]byte, error) { return append([]byte{1}, *b...), nil }
func (b *octets) UnmarshalBinary(p []byte) error {
	*b = p[1:]
	return nil
}

func TestPointerBinaryMethodOverridesUnderlyingType(t *testing.T) {
	want := octets{2, 3}
	wire, err := Marshal(&want)
	if err != nil || !bytes.Equal(wire, []byte{0xc4, 3, 1, 2, 3}) {
		t.Fatalf("Marshal = %x, %v", wire, err)
	}
	var got octets
	if err := Unmarshal(wire, &got); err != nil || !bytes.Equal(got, want) {
		t.Fatalf("Unmarshal = %x, %v", got, err)
	}
	if err := Unmarshal([]byte{1}, &got); err == nil {
		t.Fatal("accepted integer as binary payload")
	}
}

// Integers go to float fields that hold them exactly, as JavaScript encoders
// write whole numbers as integers.
func TestIntegersToFloats(t *testing.T) {
	for _, tc := range []struct {
		wire string
		dst  any
		want any
	}{
		{"0a", new(float64), 10.0}, {"f6", new(float32), float32(-10)},
		{"cf0020000000000000", new(float64), float64(1 << 53)}, {"d3ffe0000000000000", new(float64), float64(-1 << 53)},
		{"cfffffffffffffffff", new(float64), nil}, {"cf0020000000000001", new(float64), nil},
		{"ce01000001", new(float32), nil}, {"d27fffffff", new(float32), nil}, {"d3ffdfffffffffffff", new(float64), nil},
	} {
		data, _ := hex.DecodeString(tc.wire)
		err := Unmarshal(data, tc.dst)
		got := reflect.ValueOf(tc.dst).Elem().Interface()
		if tc.want == nil {
			if !errors.Is(err, codec.ErrMalformed) {
				t.Errorf("%s into %T = %v, %v; want an inexact error", tc.wire, tc.dst, got, err)
			}
		} else if err != nil || got != tc.want {
			t.Errorf("%s into %T = %v, %v", tc.wire, tc.dst, got, err)
		}
	}
}

func TestIntegerConversions(t *testing.T) {
	var u uint8
	if err := Unmarshal([]byte{0xd0, 7}, &u); err != nil || u != 7 {
		t.Fatalf("positive signed byte to uint8: %d, %v", u, err)
	}
	var out output
	if ^uint(0) > math.MaxUint32 {
		n := uint64(math.MaxUint32) + 1
		if err := out.header(int(n), 0x90, 16, 0xdc); err == nil {
			t.Fatal("encoded an unrepresentable array length")
		}
	}
}

// Equal maps encode to equal bytes, with entries in the order of their keys.
func TestDeterministicMaps(t *testing.T) {
	m := map[string]int{}
	for i := range 64 {
		m[string(rune('a'+i%26))+string(rune('a'+i/26))] = i
	}
	first, err := Marshal(map[string]any{"m": m, "n": map[int]bool{3: true, -1: false, 200: true}})
	if err != nil {
		t.Fatal(err)
	}
	for range 20 {
		again, err := Marshal(map[string]any{"n": map[int]bool{200: true, -1: false, 3: true}, "m": m})
		if err != nil || !bytes.Equal(again, first) {
			t.Fatalf("encoding changed: %x, %v", again, err)
		}
	}
	if wire, _ := Marshal(map[string]int{"b": 2, "a": 1}); hex.EncodeToString(wire) != "82a16101a16202" {
		t.Fatalf("sorted map = %x", wire)
	}
	if _, err := Marshal(map[any]int{make(chan int): 1}); !errors.Is(err, codec.ErrUnsupportedType) {
		t.Fatalf("channel key = %v", err)
	}
}

func TestAssignmentBudget(t *testing.T) {
	type wide struct{ Padding [600 << 10]byte }
	if err := UnmarshalWithBudget([]byte{0x92, 0x80, 0x80}, new([]wide), 1<<20); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		wire []byte
		dst  any
	}{
		{[]byte{0x92, 0x80, 0x80}, new([]wide)},
		{[]byte{0x82, 1, 0x80, 2, 0x80}, new(map[int]wide)},
		{[]byte{0x92, 0x91, 0x80, 0x91, 0x80}, new([][]wide)},
		{[]byte{0x92, 0x80, 0x80}, new([]*wide)},
	} {
		if err := Unmarshal(tc.wire, tc.dst); !errors.Is(err, codec.ErrMalformed) {
			t.Errorf("accepted %T: %v", tc.dst, err)
		}
	}
}
