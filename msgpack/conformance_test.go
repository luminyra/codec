package msgpack_test

import (
	"bytes"
	"encoding/hex"
	"errors"
	"fmt"
	"math"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/luminyra/codec/msgpack"
)

func decodeHex(t *testing.T, wire string) []byte {
	t.Helper()
	data, err := hex.DecodeString(wire)
	if err != nil {
		t.Fatal(err)
	}
	return data
}

// Each row gives the bytes independently of the encoder. The format-byte table
// and timestamp layouts are in https://github.com/msgpack/msgpack/blob/master/spec.md.
func TestWireVectors(t *testing.T) {
	if got := msgpack.Codec.ContentType(); got != "application/vnd.msgpack" {
		t.Fatalf("ContentType() = %q", got)
	}
	for _, tc := range []struct {
		wire  string
		value any
	}{
		{"c0", nil}, {"c2", false}, {"c3", true},
		{"00", uint64(0)}, {"7f", uint64(127)}, {"e0", int8(-32)}, {"ff", int8(-1)},
		{"cc80", uint8(128)}, {"ccff", uint8(255)},
		{"cd0100", uint16(256)}, {"cdffff", uint16(65535)},
		{"ce00010000", uint32(65536)}, {"ceffffffff", uint32(math.MaxUint32)},
		{"cf0000000100000000", uint64(1 << 32)}, {"cfffffffffffffffff", uint64(math.MaxUint64)},
		{"d0df", int8(-33)}, {"d080", int8(-128)},
		{"d1ff7f", int16(-129)}, {"d18000", int16(-32768)},
		{"d2ffff7fff", int32(-32769)}, {"d280000000", int32(math.MinInt32)},
		{"d3ffffffff7fffffff", int64(math.MinInt32 - 1)}, {"d38000000000000000", int64(math.MinInt64)},
		{"ca3fc00000", float32(1.5)}, {"cbbff0000000000000", float64(-1)},
		{"a3e88cb6", "茶"}, {"c40300ff80", []byte{0, 255, 128}},
		{"9202ff", []int{2, -1}}, {"81a36b657902", map[string]int{"key": 2}},
		{"c0", (*int)(nil)}, {"c0", []byte(nil)},
		{"c400", []byte{}}, {"90", []int{}}, {"80", map[string]int{}},
		{"d3000000000000002a", time.Duration(42)},
		{"d6fffffffffe", time.Unix(4294967294, 0).UTC()},
		{"d7ff0000000400000001", time.Unix(1, 1).UTC()},
		{"d7ff0000000100000000", time.Unix(1<<32, 0).UTC()},
		{"c70cff00000002ffffffffffffffff", time.Unix(-1, 2).UTC()},
		{"c70cff000000000000000400000000", time.Unix(1<<34, 0).UTC()},
	} {
		t.Run(fmt.Sprintf("%s/%T", tc.wire, tc.value), func(t *testing.T) {
			want := decodeHex(t, tc.wire)
			data, err := msgpack.Codec.Marshal(tc.value)
			if err != nil || !bytes.Equal(data, want) {
				t.Fatalf("Marshal(%#v) = %x, %v; want %x", tc.value, data, err, want)
			}
			var dest any
			if tc.value == nil {
				dest = new(any)
			} else {
				dest = reflect.New(reflect.TypeOf(tc.value)).Interface()
			}
			if err := msgpack.Codec.Unmarshal(want, dest); err != nil {
				t.Fatalf("Unmarshal(%x): %v", want, err)
			}
			if got := reflect.ValueOf(dest).Elem().Interface(); !reflect.DeepEqual(got, tc.value) {
				t.Fatalf("Unmarshal(%x) = %#v, want %#v", want, got, tc.value)
			}
		})
	}
}

func TestLengthBoundaries(t *testing.T) {
	for _, tc := range []struct {
		length int
		str    string
		bin    string
		array  string
		object string
	}{
		{0, "a0", "c400", "90", "80"},
		{15, "af", "c40f", "9f", "8f"},
		{16, "b0", "c410", "dc0010", "de0010"},
		{31, "bf", "c41f", "dc001f", "de001f"},
		{32, "d920", "c420", "dc0020", "de0020"},
		{255, "d9ff", "c4ff", "dc00ff", "de00ff"},
		{256, "da0100", "c50100", "dc0100", "de0100"},
		{65535, "daffff", "c5ffff", "dcffff", "deffff"},
		{65536, "db00010000", "c600010000", "dd00010000", "df00010000"},
	} {
		mapping := make(map[int]int, tc.length)
		for i := range tc.length {
			mapping[i] = i
		}
		for _, entry := range []struct {
			header string
			value  any
		}{
			{tc.str, strings.Repeat("x", tc.length)}, {tc.bin, bytes.Repeat([]byte{1}, tc.length)},
			{tc.array, make([]int, tc.length)}, {tc.object, mapping},
		} {
			t.Run(entry.header, func(t *testing.T) {
				wire, err := msgpack.Marshal(entry.value)
				if err != nil || !bytes.HasPrefix(wire, decodeHex(t, entry.header)) {
					t.Fatalf("length %d: got prefix %x, error %v", tc.length, wire[:min(5, len(wire))], err)
				}
				dest := reflect.New(reflect.TypeOf(entry.value))
				if err := msgpack.Unmarshal(wire, dest.Interface()); err != nil {
					t.Fatal(err)
				}
				if !reflect.DeepEqual(dest.Elem().Interface(), entry.value) {
					t.Fatal("value changed on round trip")
				}
			})
		}
	}
}

func TestExtensionForwarding(t *testing.T) {
	for _, tc := range []struct {
		header string
		size   int
	}{
		{"d4", 1}, {"d5", 2}, {"d6", 4}, {"d7", 8}, {"d8", 16},
		{"c700", 0}, {"c703", 3}, {"c80100", 256}, {"c900010000", 65536},
	} {
		t.Run(tc.header, func(t *testing.T) {
			wire := append(decodeHex(t, tc.header), 42)
			wire = append(wire, bytes.Repeat([]byte{0x80}, tc.size)...)
			var value any
			if err := msgpack.Unmarshal(wire, &value); err != nil {
				t.Fatal(err)
			}
			got, err := msgpack.Marshal(value)
			if err != nil || !bytes.Equal(got, wire) {
				t.Fatalf("extension %d lost in transit: got %d bytes, error %v", tc.size, len(got), err)
			}
		})
	}
}

type orderRecord struct {
	ID       int `msgpack:"order_id"`
	Name     string
	Optional string `msgpack:",omitempty"`
	Skip     string `msgpack:"-"`
	private  string
}

func TestFieldNamesAndUnknownFields(t *testing.T) {
	order := orderRecord{ID: 3, Name: "tea", Skip: "skip", private: "internal"}
	wire, err := msgpack.Marshal(order)
	if err != nil {
		t.Fatal(err)
	}
	var fields map[string]any
	if err := msgpack.Unmarshal(wire, &fields); err != nil {
		t.Fatal(err)
	}
	if len(fields) != 2 || fields["Name"] != "tea" || fields["order_id"] == nil {
		t.Fatalf("encoded fields = %#v", fields)
	}
	fields["extra"] = map[string][]int{"future": {1, 2}}
	fields["Optional"] = "present"
	wire, err = msgpack.Marshal(fields)
	if err != nil {
		t.Fatal(err)
	}
	var got orderRecord
	if err := msgpack.Unmarshal(wire, &got); err != nil {
		t.Fatal(err)
	}
	if want := (orderRecord{ID: 3, Name: "tea", Optional: "present"}); got != want {
		t.Fatalf("decoded order = %#v, want %#v", got, want)
	}
}

type binaryValue string

var errBinary = errors.New("invalid binary value")

func (v binaryValue) MarshalBinary() ([]byte, error) {
	if v == "" {
		return nil, errBinary
	}
	return []byte(v), nil
}

func (v *binaryValue) UnmarshalBinary(data []byte) error {
	if len(data) == 0 {
		return errBinary
	}
	*v = binaryValue(data)
	return nil
}

func TestBinaryMarshaler(t *testing.T) {
	wire, err := msgpack.Marshal(binaryValue("tea"))
	if err != nil || !bytes.Equal(wire, decodeHex(t, "c403746561")) {
		t.Fatalf("MarshalBinary = %x, %v", wire, err)
	}
	var got binaryValue
	if err := msgpack.Unmarshal(wire, &got); err != nil || got != "tea" {
		t.Fatalf("UnmarshalBinary = %q, %v", got, err)
	}
	if _, err := msgpack.Marshal(binaryValue("")); !errors.Is(err, errBinary) {
		t.Fatalf("marshal error = %v", err)
	}
	if err := msgpack.Unmarshal([]byte{0xc4, 0}, &got); !errors.Is(err, errBinary) {
		t.Fatalf("unmarshal error = %v", err)
	}
}

func TestCompositeMapKey(t *testing.T) {
	// A MessagePack map can use an array as its key.
	wire := decodeHex(t, "81920102a3746561")
	var value any
	if err := msgpack.Unmarshal(wire, &value); err != nil {
		t.Fatal(err)
	}
	out, err := msgpack.Marshal(value)
	if err != nil || !bytes.Equal(out, wire) {
		t.Fatalf("map key changed after forwarding: %x, %v", out, err)
	}
	var mapping map[[2]int]string
	if err := msgpack.Unmarshal(wire, &mapping); err != nil || mapping[[2]int{1, 2}] != "tea" {
		t.Fatalf("typed map = %#v, %v", mapping, err)
	}
}

func TestRejectInvalidVectors(t *testing.T) {
	for _, wire := range []string{
		"", "c1", "aa00", "ca000000", "cf", "d2ff", "dbffffffff",
		"c40000", "c8ffff", "d4", "d407", "91", "81", "8101a3",
		"d4ff01",               // timestamps require 4, 8 or 12 bytes
		"d7ffee6b280000000000", // nanoseconds equal one billion
		"c70cff3b9aca000000000000000000",
	} {
		t.Run(wire, func(t *testing.T) {
			var value any
			if err := msgpack.Unmarshal(decodeHex(t, wire), &value); err == nil {
				t.Fatalf("accepted invalid input %s", wire)
			}
		})
	}
}

func FuzzOrderRoundTrip(f *testing.F) {
	f.Add("tea", []byte{0, 255}, int64(-33), uint64(1<<34))
	f.Add("", []byte{}, int64(math.MinInt64), uint64(math.MaxUint64))
	type order struct {
		Name     string `msgpack:"item"`
		Receipt  []byte
		Quantity int64
		ID       uint64
	}
	f.Fuzz(func(t *testing.T, name string, receipt []byte, quantity int64, id uint64) {
		want := order{name, receipt, quantity, id}
		data, err := msgpack.Marshal(want)
		if err != nil {
			t.Fatal(err)
		}
		var got order
		if err := msgpack.Unmarshal(data, &got); err != nil {
			t.Fatal(err)
		}
		if !reflect.DeepEqual(got, want) {
			t.Fatalf("got %#v, want %#v", got, want)
		}
	})
}

func FuzzDecode(f *testing.F) {
	for _, data := range [][]byte{
		{}, {0xc0}, {0xc1}, {0xc4, 0}, {0xc5, 1}, {0xd6, 0xff}, {0x81, 0x91, 1, 0xc0},
		{0xdf, 0xff, 0xff, 0xff, 0xff}, {0xc7, 3, 7, 1, 2, 3},
	} {
		f.Add(data)
	}
	f.Fuzz(func(t *testing.T, data []byte) {
		var value any
		_ = msgpack.Unmarshal(data, &value)
		var order orderRecord
		_ = msgpack.Unmarshal(data, &order)
	})
}
