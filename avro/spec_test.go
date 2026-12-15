package avro_test

import (
	"bytes"
	"encoding/hex"
	"errors"
	"math"
	"math/big"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/luminyra/codec"
	"github.com/luminyra/codec/avro"
)

func codecFor(t *testing.T, schema string) codec.Codec {
	t.Helper()
	return mustCodec(t, avro.Config{Schema: schema})
}

// Wire bytes follow the binary encoding section of the Avro 1.12
// specification: zig-zag varints, little-endian IEEE 754 floats, length
// prefixed bytes and strings, and blocked arrays and maps.
func TestWireVectors(t *testing.T) {
	for _, tc := range []struct {
		schema string
		value  any
		wire   string
	}{
		{`"null"`, nil, ""},
		{`"boolean"`, true, "01"},
		{`"boolean"`, false, "00"},
		{`"int"`, int32(0), "00"},
		{`"int"`, int32(-1), "01"},
		{`"int"`, int32(1), "02"},
		{`"int"`, int32(-64), "7f"},
		{`"int"`, int32(64), "8001"},
		{`"int"`, int32(math.MaxInt32), "feffffff0f"},
		{`"int"`, int32(math.MinInt32), "ffffffff0f"},
		{`"long"`, int64(math.MaxInt64), "feffffffffffffffff01"},
		{`"long"`, int64(math.MinInt64), "ffffffffffffffffff01"},
		{`"float"`, float32(1.5), "0000c03f"},
		{`"double"`, -2.0, "00000000000000c0"},
		{`"bytes"`, []byte{0, 0xff}, "0400ff"},
		{`"string"`, "foo", "06666f6f"},
		{`"string"`, "茶", "06e88cb6"},
		{`{"type":"array","items":"long"}`, []int64{3, 27}, "04063600"},
		{`{"type":"array","items":"long"}`, []int64{}, "00"},
		{`{"type":"map","values":"long"}`, map[string]int64{"a": 1, "b": 2}, "0402610202620400"},
		{`{"type":"enum","name":"Suit","symbols":["SPADES","HEARTS"]}`, "HEARTS", "02"},
		{`{"type":"fixed","name":"Pair","size":2}`, [2]byte{1, 2}, "0102"},
		{`["null","string"]`, (*string)(nil), "00"},
		{`["null","string"]`, new("a"), "020261"},
		{`{"type":"record","name":"test","fields":[{"name":"a","type":"long"},{"name":"b","type":"string"}]}`,
			struct {
				A int64  `avro:"a"`
				B string `avro:"b"`
			}{27, "foo"}, "3606666f6f"},
	} {
		t.Run(tc.schema+"/"+tc.wire, func(t *testing.T) {
			c := codecFor(t, tc.schema)
			want, _ := hex.DecodeString(tc.wire)
			got, err := c.Marshal(tc.value)
			if err != nil || !bytes.Equal(got, want) {
				t.Fatalf("Marshal(%#v) = %x, %v; want %x", tc.value, got, err, want)
			}
			var dst reflect.Value
			if tc.value == nil {
				dst = reflect.New(reflect.TypeFor[any]())
			} else {
				dst = reflect.New(reflect.TypeOf(tc.value))
			}
			if err := c.Unmarshal(want, dst.Interface()); err != nil {
				t.Fatalf("Unmarshal(%x): %v", want, err)
			}
			if got := dst.Elem().Interface(); !reflect.DeepEqual(got, tc.value) {
				t.Fatalf("Unmarshal(%x) = %#v, want %#v", want, got, tc.value)
			}
		})
	}
}

func TestNegativeBlockCounts(t *testing.T) {
	// A block may give a negative count followed by its size in bytes.
	c := codecFor(t, `{"type":"array","items":"int"}`)
	var got []int
	if err := c.Unmarshal([]byte{0x03, 0x04, 0x02, 0x04, 0x00}, &got); err != nil || !reflect.DeepEqual(got, []int{1, 2}) {
		t.Fatalf("got %v, %v", got, err)
	}
	m := codecFor(t, `{"type":"map","values":"int"}`)
	var gm map[string]int
	if err := m.Unmarshal([]byte{0x01, 0x06, 0x02, 0x61, 0x02, 0x00}, &gm); err != nil || gm["a"] != 1 {
		t.Fatalf("got %v, %v", gm, err)
	}
}

func TestGenericValues(t *testing.T) {
	schema := `{"type":"record","name":"shop.Order","fields":[
		{"name":"id","type":"long"},
		{"name":"count","type":"int"},
		{"name":"note","type":["null","string"]},
		{"name":"tags","type":{"type":"array","items":"string"}},
		{"name":"prices","type":{"type":"map","values":"double"}},
		{"name":"status","type":{"type":"enum","name":"Status","symbols":["NEW","PAID"]}},
		{"name":"hash","type":{"type":"fixed","name":"Hash","size":2}},
		{"name":"raw","type":"bytes"},
		{"name":"ok","type":"boolean"},
		{"name":"ratio","type":"float"}]}`
	c := codecFor(t, schema)
	in := map[string]any{
		"id": int64(9), "count": 3, "note": "gift", "tags": []string{"a"},
		"prices": map[string]float64{"tea": 2.5}, "status": "PAID", "hash": []byte{1, 2},
		"raw": []byte("x"), "ok": true, "ratio": float32(0.5),
	}
	wire, err := c.Marshal(in)
	if err != nil {
		t.Fatal(err)
	}
	var out any
	if err := c.Unmarshal(wire, &out); err != nil {
		t.Fatal(err)
	}
	want := map[string]any{
		"id": int64(9), "count": 3, "note": "gift", "tags": []any{"a"},
		"prices": map[string]any{"tea": 2.5}, "status": "PAID", "hash": []byte{1, 2},
		"raw": []byte("x"), "ok": true, "ratio": float32(0.5),
	}
	if !reflect.DeepEqual(out, want) {
		t.Fatalf("got %#v\nwant %#v", out, want)
	}
	var asMap map[string]any
	if err := c.Unmarshal(wire, &asMap); err != nil || !reflect.DeepEqual(asMap, want) {
		t.Fatalf("map destination = %#v, %v", asMap, err)
	}
	in["note"] = nil
	if wire, err = c.Marshal(in); err != nil {
		t.Fatal(err)
	}
	if err := c.Unmarshal(wire, &asMap); err != nil || asMap["note"] != nil {
		t.Fatalf("null branch = %#v, %v", asMap["note"], err)
	}
}

func TestRecursiveRecordAndNamespaces(t *testing.T) {
	schema := `{"type":"record","name":"Node","namespace":"list","fields":[
		{"name":"value","type":"int"},
		{"name":"next","type":["null","Node"]},
		{"name":"kind","type":{"type":"enum","name":"Kind","namespace":"other","symbols":["A","B"]}},
		{"name":"again","type":"other.Kind"}]}`
	type node struct {
		Value int    `avro:"value"`
		Next  *node  `avro:"next"`
		Kind  string `avro:"kind"`
		Again string `avro:"again"`
		Skip  string `avro:"-"`
	}
	c := codecFor(t, schema)
	in := node{Value: 1, Kind: "A", Again: "B", Next: &node{Value: 2, Kind: "B", Again: "A"}}
	wire, err := c.Marshal(in)
	if err != nil {
		t.Fatal(err)
	}
	var out node
	if err := c.Unmarshal(wire, &out); err != nil || !reflect.DeepEqual(out, in) {
		t.Fatalf("got %#v, %v", out, err)
	}
}

func TestLogicalTypes(t *testing.T) {
	schema := `{"type":"record","name":"Event","fields":[
		{"name":"day","type":{"type":"int","logicalType":"date"}},
		{"name":"ms","type":{"type":"long","logicalType":"timestamp-millis"}},
		{"name":"us","type":{"type":"long","logicalType":"timestamp-micros"}},
		{"name":"ns","type":{"type":"long","logicalType":"timestamp-nanos"}},
		{"name":"local","type":{"type":"long","logicalType":"local-timestamp-micros"}},
		{"name":"tod","type":{"type":"int","logicalType":"time-millis"}},
		{"name":"todus","type":{"type":"long","logicalType":"time-micros"}},
		{"name":"price","type":{"type":"bytes","logicalType":"decimal","precision":9,"scale":2}},
		{"name":"debt","type":{"type":"fixed","name":"D","size":4,"logicalType":"decimal","precision":9,"scale":2}},
		{"name":"id","type":{"type":"string","logicalType":"uuid"}},
		{"name":"ignored","type":{"type":"string","logicalType":"date"}}]}`
	type event struct {
		Day     time.Time     `avro:"day"`
		Ms      time.Time     `avro:"ms"`
		Us      time.Time     `avro:"us"`
		Ns      time.Time     `avro:"ns"`
		Local   time.Time     `avro:"local"`
		Tod     time.Duration `avro:"tod"`
		TodUs   time.Duration `avro:"todus"`
		Price   big.Rat       `avro:"price"`
		Debt    *big.Rat      `avro:"debt"`
		ID      string        `avro:"id"`
		Ignored string        `avro:"ignored"`
	}
	at := time.Date(2026, 12, 7, 15, 4, 5, 123456789, time.UTC)
	in := event{
		Day: time.Date(2026, 12, 7, 0, 0, 0, 0, time.UTC), Ms: at.Truncate(time.Millisecond),
		Us: at.Truncate(time.Microsecond), Ns: at, Local: at.Truncate(time.Microsecond),
		Tod: 90 * time.Minute, TodUs: 1500 * time.Microsecond,
		Price: *big.NewRat(-12345, 100), Debt: big.NewRat(-1, 100),
		ID: "0190d3c0-0000-7000-8000-000000000000", Ignored: "2026-12-07",
	}
	c := codecFor(t, schema)
	wire, err := c.Marshal(in)
	if err != nil {
		t.Fatal(err)
	}
	var out event
	if err := c.Unmarshal(wire, &out); err != nil {
		t.Fatal(err)
	}
	if !out.Day.Equal(in.Day) || !out.Ms.Equal(in.Ms) || !out.Us.Equal(in.Us) || !out.Ns.Equal(in.Ns) ||
		out.Tod != in.Tod || out.TodUs != in.TodUs || out.Price.Cmp(&in.Price) != 0 || out.Debt.Cmp(in.Debt) != 0 ||
		out.ID != in.ID || out.Ignored != in.Ignored || !out.Local.Equal(in.Local) {
		t.Fatalf("got %+v\nwant %+v", out, in)
	}
	// The decimal -123.45 is the unscaled value -12345: 0xcfc7 in two's complement.
	price := codecFor(t, `{"type":"bytes","logicalType":"decimal","precision":9,"scale":2}`)
	if got, err := price.Marshal(big.NewRat(-12345, 100)); err != nil || !bytes.Equal(got, []byte{4, 0xcf, 0xc7}) {
		t.Fatalf("decimal bytes = %x, %v", got, err)
	}
	for _, bad := range []*big.Rat{big.NewRat(1, 1000), big.NewRat(1_000_000_000, 1)} {
		if _, err := price.Marshal(bad); err == nil {
			t.Fatalf("encoded %v", bad)
		}
	}
	var generic map[string]any
	if err := c.Unmarshal(wire, &generic); err != nil {
		t.Fatal(err)
	}
	if _, ok := generic["day"].(time.Time); !ok {
		t.Fatalf("generic date = %T", generic["day"])
	}
	if r, ok := generic["price"].(*big.Rat); !ok || r.Cmp(&in.Price) != 0 {
		t.Fatalf("generic decimal = %#v", generic["price"])
	}
}

func TestSchemaResolution(t *testing.T) {
	for _, tc := range []struct {
		name, writer, reader string
		in, want             any
	}{
		{"int to long", `"int"`, `"long"`, 7, int64(7)},
		{"int to float", `"int"`, `"float"`, 7, float32(7)},
		{"long to double", `"long"`, `"double"`, int64(7), 7.0},
		{"float to double", `"float"`, `"double"`, float32(1.5), 1.5},
		{"string to bytes", `"string"`, `"bytes"`, "hi", []byte("hi")},
		{"bytes to string", `"bytes"`, `"string"`, []byte("hi"), "hi"},
		{"writer union", `["null","int"]`, `"long"`, 5, int64(5)},
		{"reader union", `"int"`, `["null","long"]`, 5, int64(5)},
		{"enum default", `{"type":"enum","name":"E","symbols":["A","B","C"]}`,
			`{"type":"enum","name":"E","symbols":["A","B"],"default":"A"}`, "C", "A"},
		{"alias", `{"type":"record","name":"Old","fields":[{"name":"n","type":"int"}]}`,
			`{"type":"record","name":"New","aliases":["Old"],"fields":[{"name":"count","aliases":["n"],"type":"int"}]}`,
			map[string]any{"n": 3}, map[string]any{"count": 3}},
		{"nested default", `{"type":"record","name":"R","fields":[]}`,
			`{"type":"record","name":"R","fields":[
				{"name":"tags","type":{"type":"array","items":"string"},"default":["x"]},
				{"name":"opt","type":["null","int"],"default":null},
				{"name":"blob","type":"bytes","default":"ÿ"},
				{"name":"sub","type":{"type":"record","name":"S","fields":[{"name":"v","type":"double","default":1}]},"default":{}}]}`,
			map[string]any{}, map[string]any{"tags": []any{"x"}, "opt": nil, "blob": []byte{0xff}, "sub": map[string]any{"v": 1.0}}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c := mustCodec(t, avro.Config{Schema: tc.writer, ReaderSchema: tc.reader})
			wire, err := c.Marshal(tc.in)
			if err != nil {
				t.Fatal(err)
			}
			var got any
			if err := c.Unmarshal(wire, &got); err != nil || !reflect.DeepEqual(got, tc.want) {
				t.Fatalf("got %#v, %v; want %#v", got, err, tc.want)
			}
		})
	}
	// Defaults are copied into each result, never shared between decodes.
	c := mustCodec(t, avro.Config{Schema: `{"type":"record","name":"R","fields":[]}`,
		ReaderSchema: `{"type":"record","name":"R","fields":[{"name":"tags","type":{"type":"array","items":"string"},"default":["x"]}]}`})
	var first, second map[string]any
	_ = c.Unmarshal(nil, &first)
	first["tags"].([]any)[0] = "changed"
	if err := c.Unmarshal(nil, &second); err != nil || second["tags"].([]any)[0] != "x" {
		t.Fatalf("default was aliased: %v, %v", second, err)
	}
	// An enum symbol unknown to a reader without a default fails when read.
	strict := mustCodec(t, avro.Config{Schema: `{"type":"enum","name":"E","symbols":["A","B"]}`, ReaderSchema: `{"type":"enum","name":"E","symbols":["A"]}`})
	if err := strict.Unmarshal([]byte{2}, new(string)); err == nil {
		t.Fatal("accepted an unknown enum symbol")
	}
	// A writer union branch the reader cannot accept fails when read.
	partial := mustCodec(t, avro.Config{Schema: `["null","string"]`, ReaderSchema: `"string"`})
	if err := partial.Unmarshal([]byte{0}, new(string)); err == nil {
		t.Fatal("read null as a string")
	}
}

func TestIncompatibleSchemas(t *testing.T) {
	for _, tc := range [][2]string{
		{`"long"`, `"int"`},
		{`"string"`, `["null","int"]`},
		{`{"type":"record","name":"A","fields":[]}`, `{"type":"record","name":"B","fields":[]}`},
		{`{"type":"record","name":"A","fields":[]}`, `{"type":"record","name":"A","fields":[{"name":"x","type":"int"}]}`},
		{`{"type":"fixed","name":"F","size":2}`, `{"type":"fixed","name":"F","size":3}`},
		{`{"type":"array","items":"long"}`, `{"type":"array","items":"int"}`},
		{`{"type":"map","values":"long"}`, `{"type":"map","values":"int"}`},
		{`{"type":"record","name":"A","fields":[{"name":"x","type":"long"}]}`, `{"type":"record","name":"A","fields":[{"name":"x","type":"int"}]}`},
		{`["int","long"]`, `"string"`},
	} {
		if _, err := avro.New(avro.Config{Schema: tc[0], ReaderSchema: tc[1]}); err == nil {
			t.Errorf("accepted writer %s with reader %s", tc[0], tc[1])
		}
	}
}

func TestInvalidSchemaDefinitions(t *testing.T) {
	for _, s := range []string{
		`"null" "null"`, `{}`, `{"type":7}`, `42`, `[]`, `[["int"]]`, `["int","int"]`,
		`{"type":"record","name":"1x","fields":[]}`, `{"type":"record","name":"R"}`,
		`{"type":"record","name":"R","fields":[{"name":"a","type":"int"},{"name":"a","type":"int"}]}`,
		`{"type":"record","name":"R","fields":[7]}`,
		`{"type":"record","name":"R","fields":[{"name":"a"}]}`,
		`{"type":"record","name":"R","fields":[{"name":"a","type":"nope"}]}`,
		`{"type":"record","name":"R","fields":[{"name":"a","type":"int","default":"x"}]}`,
		`{"type":"record","name":"R","fields":[{"name":"a","type":"int","default":4294967296}]}`,
		`{"type":"record","name":"R","fields":[{"name":"a","type":["null","int"],"default":"x"}]}`,
		`{"type":"record","name":"R","fields":[{"name":"a","type":"bytes","default":"Ā"}]}`,
		`{"type":"record","name":"R","fields":[{"name":"a","type":{"type":"record","name":"S","fields":[{"name":"b","type":"int"}]},"default":{}}]}`,
		`[{"type":"record","name":"R","fields":[]},{"type":"record","name":"R","fields":[]}]`,
		`{"type":"record","name":"int","fields":[]}`,
		`{"type":"enum","name":"E","symbols":["A","A"]}`, `{"type":"enum","name":"E"}`,
		`{"type":"enum","name":"E","symbols":["A"],"default":"B"}`,
		`{"type":"fixed","name":"F"}`, `{"type":"fixed","name":"F","size":-1}`, `{"type":"fixed","name":"F","size":1.5}`,
		`{"type":"array"}`, `{"type":"map"}`, `{"type":"nope"}`,
		`{"type":"array","items":{"type":"enum","name":"E","symbols":["A"]}},"E"`,
		``, `{"type":"int"`, `{"type":"int",}`, `{"type":"int","type":"long"}`, `["int",`, `["int" "long"]`, `{"type"`,
		`{"type":"record","name":"R","fields":[{"name":"a","type":"long","default":9223372036854775808}]}`,
	} {
		if _, err := avro.New(avro.Config{Schema: s}); err == nil {
			t.Errorf("accepted %s", s)
		}
	}
	// A reference may not carry attributes, but a nested type object may wrap a schema.
	if _, err := avro.New(avro.Config{Schema: `[{"type":"enum","name":"E","symbols":["A"]},{"type":"E","x":1}]`}); err == nil {
		t.Error("accepted a reference with attributes")
	}
	if _, err := avro.New(avro.Config{Schema: `{"type":{"type":"array","items":"int"}}`}); err != nil {
		t.Error(err)
	}
	// Invalid logical types fall back to the underlying type.
	for _, s := range []string{
		`{"type":"bytes","logicalType":"decimal","precision":0}`,
		`{"type":"fixed","name":"F","size":1,"logicalType":"decimal","precision":5}`,
		`{"type":"string","logicalType":"timestamp-millis"}`,
		`{"type":"long","logicalType":"unknown"}`,
	} {
		if _, err := avro.New(avro.Config{Schema: s}); err != nil {
			t.Errorf("rejected %s: %v", s, err)
		}
	}
}

func TestEncodeErrors(t *testing.T) {
	for _, tc := range []struct {
		schema string
		value  any
	}{
		{`"null"`, 1}, {`"boolean"`, 1}, {`"int"`, "x"}, {`"int"`, int64(math.MaxInt32) + 1},
		{`"long"`, uint64(math.MaxUint64)}, {`"float"`, 1}, {`"double"`, "x"},
		{`"string"`, 1}, {`"bytes"`, "x"}, {`"int"`, nil},
		{`{"type":"fixed","name":"F","size":2}`, []byte{1}},
		{`{"type":"enum","name":"E","symbols":["A"]}`, "B"}, {`{"type":"enum","name":"E","symbols":["A"]}`, 0},
		{`{"type":"array","items":"int"}`, 1}, {`{"type":"array","items":"int"}`, []string{"x"}},
		{`{"type":"map","values":"int"}`, map[int]int{}}, {`{"type":"map","values":"int"}`, map[string]string{"a": "b"}},
		{`{"type":"record","name":"R","fields":[{"name":"a","type":"int"}]}`, 1},
		{`{"type":"record","name":"R","fields":[{"name":"a","type":"int"}]}`, map[string]any{"a": "x"}},
		{`["null","int"]`, "x"},
		{`{"type":"int","logicalType":"date"}`, time.Date(9999999, 1, 1, 0, 0, 0, 0, time.UTC)},
	} {
		if _, err := codecFor(t, tc.schema).Marshal(tc.value); err == nil {
			t.Errorf("%s accepted %#v", tc.schema, tc.value)
		}
	}
	// A struct without a field that has a default encodes the default.
	c := codecFor(t, `{"type":"record","name":"R","fields":[{"name":"a","type":"int","default":4}]}`)
	if wire, err := c.Marshal(struct{}{}); err != nil || !bytes.Equal(wire, []byte{8}) {
		t.Fatalf("default = %x, %v", wire, err)
	}
	// Unsigned and named integer types are accepted within range.
	type units uint16
	if wire, err := codecFor(t, `"int"`).Marshal(units(64)); err != nil || !bytes.Equal(wire, []byte{0x80, 1}) {
		t.Fatalf("unsigned = %x, %v", wire, err)
	}
}

func TestDecodeErrors(t *testing.T) {
	for _, tc := range []struct {
		schema string
		wire   []byte
		dst    any
	}{
		{`"boolean"`, []byte{2}, new(bool)},
		{`"boolean"`, nil, new(bool)},
		{`"int"`, []byte{0x80, 0x80, 0x80, 0x80, 0x10}, new(int32)},
		{`"long"`, bytes.Repeat([]byte{0xff}, 10), new(int64)},
		{`"long"`, append(bytes.Repeat([]byte{0xff}, 9), 0x02), new(int64)},
		{`"float"`, []byte{0, 0}, new(float32)},
		{`"double"`, []byte{0}, new(float64)},
		{`"string"`, []byte{0x10, 'a'}, new(string)},
		{`"string"`, []byte{0x01}, new(string)},
		{`{"type":"fixed","name":"F","size":2}`, []byte{1}, new([2]byte)},
		{`{"type":"enum","name":"E","symbols":["A"]}`, []byte{2}, new(string)},
		{`["null","int"]`, []byte{4}, new(any)},
		{`["null","int"]`, []byte{1}, new(any)},
		{`{"type":"array","items":"long"}`, []byte{0x7e}, new([]int64)},
		{`{"type":"array","items":"null"}`, []byte{0xa2, 0x9c, 0x01, 0}, new([]any)},
		{`{"type":"array","items":"int"}`, []byte{0x01, 0x80}, new([]int)},
		{`{"type":"array","items":"int"}`, []byte{0xff, 0xff, 0xff, 0xff, 0xff, 0xff, 0xff, 0xff, 0xff, 0x01}, new([]int)},
		{`{"type":"map","values":"int"}`, []byte{0x02, 0x10}, new(map[string]int)},
		{`{"type":"map","values":"int"}`, []byte{0x02, 0x02, 'a'}, new(map[string]int)},
		{`{"type":"record","name":"R","fields":[{"name":"a","type":"int"}]}`, []byte{}, new(map[string]any)},
		// Type mismatches between the schema and the destination.
		{`"int"`, []byte{2}, new(string)},
		{`"int"`, []byte{0xfe, 0x03}, new(int8)},
		{`"int"`, []byte{1}, new(uint)},
		{`"long"`, []byte{0xfe, 0xff, 0xff, 0xff, 0xff, 0xff, 0xff, 0xff, 0x7f}, new(float64)},
		{`"string"`, []byte{0}, new(int)},
		{`"bytes"`, []byte{0}, new(string)},
		{`"boolean"`, []byte{1}, new(int)},
		{`"double"`, make([]byte, 8), new(int)},
		{`{"type":"fixed","name":"F","size":2}`, []byte{1, 2}, new([3]byte)},
		{`{"type":"array","items":"int"}`, []byte{2, 2, 0}, new(map[string]int)},
		{`{"type":"array","items":"int"}`, []byte{2, 2, 0}, new([2]int)},
		{`{"type":"array","items":"int"}`, []byte{2, 2, 0}, new([]string)},
		{`{"type":"array","items":"int"}`, []byte{2, 2, 0}, new([1]string)},
		{`{"type":"map","values":"int"}`, []byte{2, 2, 'a', 2, 0}, new(map[int]int)},
		{`{"type":"map","values":"int"}`, []byte{2, 2, 'a', 2, 0}, new(map[string]string)},
		{`{"type":"record","name":"R","fields":[{"name":"a","type":"int"}]}`, []byte{2}, new(int)},
		{`{"type":"record","name":"R","fields":[{"name":"a","type":"int"}]}`, []byte{2}, new(struct {
			A string `avro:"a"`
		})},
		{`{"type":"record","name":"R","fields":[{"name":"a","type":"int"}]}`, []byte{2}, new(map[string]string)},
		{`"null"`, nil, new(int)},
		{`"int"`, []byte{2}, new(error)},
	} {
		if err := codecFor(t, tc.schema).Unmarshal(tc.wire, tc.dst); err == nil {
			t.Errorf("%s accepted %x into %T", tc.schema, tc.wire, tc.dst)
		}
	}
	if err := codecFor(t, `"int"`).Unmarshal([]byte{2}, new(float32)); err != nil {
		t.Errorf("int into float32: %v", err)
	}
}

func TestDestinationReuse(t *testing.T) {
	c := codecFor(t, `{"type":"map","values":["null","long"]}`)
	wire, err := c.Marshal(map[string]any{"a": nil, "b": int64(2)})
	if err != nil {
		t.Fatal(err)
	}
	type counts map[string]*int64
	dst := counts{"old": new(int64)}
	if err := c.Unmarshal(wire, &dst); err != nil || dst["a"] != nil || *dst["b"] != 2 || dst["old"] == nil {
		t.Fatalf("got %v, %v", dst, err)
	}
	var arr [2]byte
	if err := codecFor(t, `"bytes"`).Unmarshal([]byte{4, 1, 2}, &arr); err != nil || arr != [2]byte{1, 2} {
		t.Fatalf("bytes into array = %v, %v", arr, err)
	}
	var list []int
	if err := codecFor(t, `["null",{"type":"array","items":"int"}]`).Unmarshal([]byte{0}, &list); err != nil || list != nil {
		t.Fatalf("null into slice = %v, %v", list, err)
	}
}

func FuzzUnmarshal(f *testing.F) {
	schema := `{"type":"record","name":"R","fields":[
		{"name":"a","type":["null","long","string"]},
		{"name":"b","type":{"type":"array","items":{"type":"map","values":"bytes"}}},
		{"name":"c","type":{"type":"enum","name":"E","symbols":["X","Y"]}},
		{"name":"d","type":{"type":"fixed","name":"F","size":3}},
		{"name":"e","type":"double"}]}`
	c, err := avro.New(avro.Config{Schema: schema})
	if err != nil {
		f.Fatal(err)
	}
	seed, err := c.Marshal(map[string]any{"a": "x", "b": []map[string][]byte{{"k": {1}}}, "c": "Y", "d": []byte{1, 2, 3}, "e": 1.5})
	if err != nil {
		f.Fatal(err)
	}
	f.Add(seed)
	f.Add([]byte{})
	f.Add(seed[:len(seed)/2])
	f.Add([]byte{0x02, 0x80, 0x80, 0x80, 0x80, 0x10})
	f.Fuzz(func(t *testing.T, data []byte) {
		var v any
		if c.Unmarshal(data, &v) != nil {
			return
		}
		// Whatever decodes must encode again, and that encoding must be stable.
		// Byte equality also covers NaN, which DeepEqual never matches.
		again, err := c.Marshal(v)
		if err != nil {
			t.Fatalf("re-encode %#v: %v", v, err)
		}
		var w any
		if err := c.Unmarshal(again, &w); err != nil {
			t.Fatalf("decode re-encoded %x: %v", again, err)
		}
		if third, err := c.Marshal(w); err != nil || !bytes.Equal(third, again) {
			t.Fatalf("encoding changed from %x to %x (%v)", again, third, err)
		}
	})
}

func TestErrorsWrapUnsupportedType(t *testing.T) {
	err := codecFor(t, `"int"`).Unmarshal([]byte{2}, 0)
	if !errors.Is(err, codec.ErrUnsupportedType) || !strings.Contains(err.Error(), "pointer") {
		t.Fatal(err)
	}
}

func TestDefaultsOfEveryType(t *testing.T) {
	reader := `{"type":"record","name":"R","namespace":"ns","fields":[
		{"name":"b","type":"boolean","default":true},
		{"name":"i","type":"int","default":-3},
		{"name":"l","type":"long","default":9007199254740993},
		{"name":"f","type":"float","default":1.5},
		{"name":"d","type":"double","default":-0.25},
		{"name":"s","type":"string","default":"x"},
		{"name":"n","type":"null","default":null},
		{"name":"e","type":{"type":"enum","name":"E","symbols":["A","B"]},"default":"B"},
		{"name":"x","type":{"type":"fixed","name":"X","size":2},"default":"\u0001\u0002"},
		{"name":"m","type":{"type":"map","values":"int"},"default":{"k":1}},
		{"name":"u","type":["string","null"],"default":"y"},
		{"name":"empty","type":{"type":"record","name":"Empty","fields":[{"name":"z","type":"null"}]},"default":{"z":null}},
		{"name":"zs","type":{"type":"array","items":"Empty"},"default":[]}]}`
	c := mustCodec(t, avro.Config{Schema: `{"type":"record","name":"ns.R","fields":[]}`, ReaderSchema: reader})
	var got map[string]any
	if err := c.Unmarshal(nil, &got); err != nil {
		t.Fatal(err)
	}
	want := map[string]any{
		"b": true, "i": -3, "l": int64(9007199254740993), "f": float32(1.5), "d": -0.25, "s": "x", "n": nil,
		"e": "B", "x": []byte{1, 2}, "m": map[string]any{"k": 1}, "u": "y",
		"empty": map[string]any{"z": nil}, "zs": []any{},
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("got %#v\nwant %#v", got, want)
	}
	for _, bad := range []string{
		`{"name":"a","type":"boolean","default":1}`, `{"name":"a","type":"long","default":"1"}`,
		`{"name":"a","type":"float","default":"1"}`, `{"name":"a","type":"string","default":1}`,
		`{"name":"a","type":"null","default":0}`, `{"name":"a","type":{"type":"fixed","name":"F","size":2},"default":"\u0001"}`,
		`{"name":"a","type":{"type":"enum","name":"E","symbols":["A"]},"default":"B"}`,
		`{"name":"a","type":{"type":"array","items":"int"},"default":["x"]}`,
		`{"name":"a","type":{"type":"map","values":"int"},"default":{"k":"x"}}`,
		`{"name":"a","type":{"type":"record","name":"S","fields":[{"name":"b","type":"int"}]},"default":{"b":"x"}}`,
		`{"name":"a","type":"int","aliases":["old"],"default":1.5}`,
	} {
		if _, err := avro.New(avro.Config{Schema: `{"type":"record","name":"R","fields":[` + bad + `]}`}); err == nil {
			t.Errorf("accepted default %s", bad)
		}
	}
	// Arrays of zero-width items are limited like maps, since their blocks occupy no bytes.
	zeros := codecFor(t, `{"type":"array","items":{"type":"record","name":"Z","fields":[{"name":"f","type":{"type":"fixed","name":"F0","size":0}}]}}`)
	if err := zeros.Unmarshal([]byte{0xa2, 0x9c, 0x01, 0}, new(any)); err == nil {
		t.Error("accepted 10,001 zero-width items")
	}
	if err := zeros.Unmarshal([]byte{0x04, 0}, new(any)); err != nil {
		t.Error(err)
	}
	// A recursive record is never zero-width, so its blocks are bounded by the input.
	list := codecFor(t, `{"type":"array","items":{"type":"record","name":"L","fields":[{"name":"next","type":["null","L"]}]}}`)
	if err := list.Unmarshal([]byte{0x04, 0, 0, 0}, new(any)); err != nil {
		t.Error(err)
	}
}

func TestNamesAndPrecision(t *testing.T) {
	for _, s := range []string{
		`{"type":"record","name":"a.b.C","aliases":["Old","x.Y"],"fields":[{"name":"_f1","type":"int"}]}`,
		`{"type":"fixed","name":"Money","size":16,"logicalType":"decimal","precision":38,"scale":2}`,
	} {
		if _, err := avro.New(avro.Config{Schema: s}); err != nil {
			t.Errorf("rejected %s: %v", s, err)
		}
	}
	for _, s := range []string{
		`{"type":"record","name":"a..C","fields":[]}`, `{"type":"record","name":"a-b","fields":[]}`,
		`{"type":"record","name":"","fields":[]}`, `{"type":"fixed","name":"F","size":"2"}`,
	} {
		if _, err := avro.New(avro.Config{Schema: s}); err == nil {
			t.Errorf("accepted %s", s)
		}
	}
	// 16 bytes hold 38 digits; a 39-digit precision falls back to plain fixed.
	c := codecFor(t, `{"type":"fixed","name":"Money","size":16,"logicalType":"decimal","precision":39,"scale":2}`)
	if _, err := c.Marshal(big.NewRat(1, 1)); err == nil {
		t.Error("treated an invalid decimal as a logical type")
	}
	// A zero-size fixed cannot carry a decimal either.
	if _, err := avro.New(avro.Config{Schema: `{"type":"fixed","name":"F","size":0,"logicalType":"decimal","precision":1}`}); err != nil {
		t.Error(err)
	}
	// Map keys are encoded in sorted order, so equal maps encode equally.
	m := codecFor(t, `{"type":"map","values":"int"}`)
	a, _ := m.Marshal(map[string]int{"b": 1, "a": 2, "c": 3})
	b, _ := m.Marshal(map[string]int{"c": 3, "a": 2, "b": 1})
	if !bytes.Equal(a, b) {
		t.Error("map encoding depends on iteration order")
	}
}

func TestStructFieldNames(t *testing.T) {
	c := codecFor(t, `{"type":"record","name":"R","fields":[{"name":"ID","type":"long"},{"name":"n","type":"int"}]}`)
	type row struct {
		ID     int64
		N      int32 `avro:"n,omitempty"`
		hidden int
	}
	wire, err := c.Marshal(row{ID: 1, N: 2})
	if err != nil {
		t.Fatal(err)
	}
	var got row
	if err := c.Unmarshal(wire, &got); err != nil || got.ID != 1 || got.N != 2 || got.hidden != 0 {
		t.Fatalf("got %+v, %v", got, err)
	}
	// Integers also decode into unsigned and floating-point destinations.
	var u struct {
		ID uint64  `avro:"ID"`
		N  float64 `avro:"n"`
	}
	if err := c.Unmarshal(wire, &u); err != nil || u.ID != 1 || u.N != 2 {
		t.Fatalf("got %+v, %v", u, err)
	}
}

type A struct {
	ID int64 `avro:"id"`
}

type B struct {
	ID   int64  `avro:"id"`
	Name string `avro:"name"`
}

type Foo struct {
	Y int32 `avro:"y"`
}

// A union encodes a value in the branch of its own type before any other
// branch that holds it without loss, and data written with a schema reads
// back through the branch it was written in.
func TestUnionBranches(t *testing.T) {
	records := `[{"type":"record","name":"A","fields":[{"name":"id","type":"long"}]},
		{"type":"record","name":"B","fields":[{"name":"id","type":"long"},{"name":"name","type":"string"}]}]`
	foos := `[{"type":"record","name":"Foo","namespace":"a","fields":[{"name":"x","type":"int"}]},
		{"type":"record","name":"Foo","namespace":"b","fields":[{"name":"y","type":"int"}]}]`
	for _, tc := range []struct {
		schema string
		value  any
		want   any
	}{
		{`["string","bytes"]`, []byte{1, 2, 0xff}, []byte{1, 2, 0xff}},
		{`["bytes","string"]`, "s", "s"},
		{`["long","int"]`, int32(5), 5},
		{`["long","int"]`, int64(5), int64(5)},
		{`["int","string"]`, int64(5), 5},
		{`["float","double"]`, 0.1, 0.1},
		{`["float","double"]`, float32(0.5), float32(0.5)},
		{`["double","float"]`, float32(0.5), float32(0.5)},
		{`["float","string"]`, 0.5, float32(0.5)},
		{records, B{7, "bob"}, map[string]any{"id": int64(7), "name": "bob"}},
		{records, A{7}, map[string]any{"id": int64(7)}},
		{records, struct {
			ID   int64  `avro:"id"`
			Name string `avro:"name"`
		}{7, "bob"}, map[string]any{"id": int64(7), "name": "bob"}},
		{records, map[string]any{"id": 7, "name": "bob"}, map[string]any{"id": int64(7), "name": "bob"}},
		{foos, Foo{3}, map[string]any{"y": 3}},
	} {
		for _, reader := range []string{"", tc.schema} {
			c := mustCodec(t, avro.Config{Schema: tc.schema, ReaderSchema: reader})
			wire, err := c.Marshal(tc.value)
			if err != nil {
				t.Fatalf("%s: Marshal(%#v): %v", tc.schema, tc.value, err)
			}
			var got any
			if err := c.Unmarshal(wire, &got); err != nil || !reflect.DeepEqual(got, tc.want) {
				t.Errorf("%s: %#v read back as %#v, %v", tc.schema, tc.value, got, err)
			}
		}
	}
	var raw []byte
	c := codecFor(t, `["string","bytes"]`)
	wire, _ := c.Marshal([]byte("x"))
	if err := c.Unmarshal(wire, &raw); err != nil || string(raw) != "x" {
		t.Fatalf("bytes branch into []byte = %q, %v", raw, err)
	}
	// A reader union prefers the branch of the writer's own type to one
	// that matches by promotion.
	promoted := mustCodec(t, avro.Config{Schema: `"int"`, ReaderSchema: `["long","int"]`})
	wire, _ = promoted.Marshal(5)
	var got any
	if err := promoted.Unmarshal(wire, &got); err != nil || got != 5 {
		t.Fatalf("int read through [long, int] = %#v, %v", got, err)
	}
	if _, err := codecFor(t, records).Marshal(struct{ Other int }{}); !errors.Is(err, codec.ErrUnsupportedType) {
		t.Fatalf("struct of no branch: %v", err)
	}
}

// Logical values outside the range of their encoding return an error instead
// of writing data that cannot be read back or a different instant.
func TestLogicalRanges(t *testing.T) {
	for _, tc := range []struct {
		schema string
		value  any
	}{
		{`{"type":"int","logicalType":"time-millis"}`, 720 * time.Hour},
		{`{"type":"long","logicalType":"timestamp-nanos"}`, time.Date(2300, 1, 1, 0, 0, 0, 0, time.UTC)},
		{`{"type":"long","logicalType":"local-timestamp-nanos"}`, time.Time{}},
	} {
		if _, err := codecFor(t, tc.schema).Marshal(tc.value); err == nil || !strings.Contains(err.Error(), "range") {
			t.Errorf("%s accepted %v: %v", tc.schema, tc.value, err)
		}
	}
	c := codecFor(t, `{"type":"int","logicalType":"time-millis"}`)
	wire, err := c.Marshal(24 * time.Hour)
	var d time.Duration
	if err != nil || c.Unmarshal(wire, &d) != nil || d != 24*time.Hour {
		t.Fatalf("time-millis round trip = %v, %v", d, err)
	}
}

// A union field default may match any branch; the first that matches holds it.
func TestUnionDefaults(t *testing.T) {
	c := mustCodec(t, avro.Config{
		Schema: `{"type":"record","name":"R","fields":[]}`,
		ReaderSchema: `{"type":"record","name":"R","fields":[
			{"name":"s","type":["null","string"],"default":"abc"},
			{"name":"n","type":["string","null"],"default":null},
			{"name":"f","type":["float","int"],"default":1}]}`,
	})
	var got map[string]any
	if err := c.Unmarshal(nil, &got); err != nil || got["s"] != "abc" || got["n"] != nil || got["f"] != float32(1) {
		t.Fatalf("defaults = %#v, %v", got, err)
	}
}

// Decoding errors match codec.ErrMalformed and type errors
// codec.ErrUnsupportedType, never both.
func TestErrorClasses(t *testing.T) {
	c := codecFor(t, `{"type":"record","name":"R","fields":[{"name":"a","type":"int"}]}`)
	for _, wire := range [][]byte{nil, {0x80}, {2, 0}} {
		if err := c.Unmarshal(wire, new(map[string]any)); !errors.Is(err, codec.ErrMalformed) || errors.Is(err, codec.ErrUnsupportedType) {
			t.Errorf("%x: %v", wire, err)
		}
	}
	if err := c.Unmarshal([]byte{2}, new(string)); !errors.Is(err, codec.ErrMalformed) {
		t.Errorf("mismatched destination: %v", err)
	}
	framed := mustCodec(t, avro.Config{Schema: `"int"`, SchemaID: 9})
	if err := framed.Unmarshal([]byte{0, 0, 0, 0, 8, 2}, new(int)); !errors.Is(err, codec.ErrMalformed) {
		t.Errorf("wrong schema ID: %v", err)
	}
	if err := framed.Unmarshal([]byte{1}, 0); !errors.Is(err, codec.ErrUnsupportedType) || errors.Is(err, codec.ErrMalformed) {
		t.Errorf("non-pointer: %v", err)
	}
	for _, v := range []any{make(chan int), map[string]any{"a": "x"}, nil} {
		if _, err := c.Marshal(v); !errors.Is(err, codec.ErrUnsupportedType) {
			t.Errorf("Marshal(%#v) = %v", v, err)
		}
	}
}

// Two struct fields with the same Avro name are an error in both directions
// instead of encoding one of them silently.
func TestDuplicateFieldNames(t *testing.T) {
	type dup struct {
		A int64 `avro:"id"`
		B int64 `avro:"id"`
	}
	c := codecFor(t, `{"type":"record","name":"R","fields":[{"name":"id","type":"long"}]}`)
	if _, err := c.Marshal(dup{1, 2}); !errors.Is(err, codec.ErrUnsupportedType) || !strings.Contains(err.Error(), `"id"`) {
		t.Fatalf("Marshal = %v", err)
	}
	if err := c.Unmarshal([]byte{2}, new(dup)); !errors.Is(err, codec.ErrUnsupportedType) || errors.Is(err, codec.ErrMalformed) {
		t.Fatalf("Unmarshal = %v", err)
	}
}

// A Union value selects its branch before the automatic rule, and decoding
// into a Union reports the branch.
func TestExplicitUnion(t *testing.T) {
	schema := `["null","int","long","float","double","string",
		{"type":"enum","name":"E","symbols":["A"]},
		{"type":"record","name":"Rec","namespace":"ns","fields":[{"name":"a","type":"int"}]},
		{"type":"long","logicalType":"timestamp-millis"}]`
	if _, err := avro.New(avro.Config{Schema: schema}); err == nil {
		t.Fatal("accepted two long branches")
	}
	schema = strings.Replace(schema, `,
		{"type":"long","logicalType":"timestamp-millis"}`, "", 1)
	c := codecFor(t, schema)
	for _, tc := range []struct {
		in   avro.Union
		want avro.Union
	}{
		{avro.Union{Type: "long", Value: int32(5)}, avro.Union{Type: "long", Value: int64(5)}},
		{avro.Union{Type: "int", Value: int64(5)}, avro.Union{Type: "int", Value: 5}},
		{avro.Union{Type: "double", Value: float32(0.5)}, avro.Union{Type: "double", Value: 0.5}},
		{avro.Union{Type: "string", Value: "A"}, avro.Union{Type: "string", Value: "A"}},
		{avro.Union{Type: "E", Value: "A"}, avro.Union{Type: "E", Value: "A"}},
		{avro.Union{Type: "Rec", Value: map[string]any{"a": 1}}, avro.Union{Type: "ns.Rec", Value: map[string]any{"a": 1}}},
		{avro.Union{Type: "ns.Rec", Value: map[string]any{"a": 1}}, avro.Union{Type: "ns.Rec", Value: map[string]any{"a": 1}}},
		{avro.Union{Type: "null"}, avro.Union{Type: "null"}},
	} {
		for _, in := range []any{tc.in, &tc.in} {
			wire, err := c.Marshal(in)
			if err != nil {
				t.Fatalf("Marshal(%+v): %v", tc.in, err)
			}
			var got avro.Union
			if err := c.Unmarshal(wire, &got); err != nil || !reflect.DeepEqual(got, tc.want) {
				t.Errorf("%+v read back as %+v, %v", tc.in, got, err)
			}
			ptr := &avro.Union{Type: "stale"}
			if err := c.Unmarshal(wire, &ptr); err != nil || (tc.want.Type == "null") != (ptr == nil) || (ptr != nil && !reflect.DeepEqual(*ptr, tc.want)) {
				t.Errorf("%+v read back as %+v, %v", tc.in, ptr, err)
			}
		}
	}
	// Without a Union the automatic rule applies.
	wire, _ := c.Marshal("A")
	var got avro.Union
	if err := c.Unmarshal(wire, &got); err != nil || got.Type != "string" {
		t.Fatalf("automatic branch %+v, %v", got, err)
	}

	// Union fields, and a Union for a schema that is not a union.
	type event struct {
		V avro.Union  `avro:"v"`
		P *avro.Union `avro:"p"`
		N avro.Union  `avro:"n"`
	}
	rec := codecFor(t, `{"type":"record","name":"event","fields":[
		{"name":"v","type":["int","long"]},{"name":"p","type":["null","string"]},{"name":"n","type":"long"}]}`)
	in := event{avro.Union{Type: "long", Value: 1}, &avro.Union{Type: "string", Value: "x"}, avro.Union{Type: "long", Value: 2}}
	wire, err := rec.Marshal(in)
	if err != nil {
		t.Fatal(err)
	}
	var out event
	if err := rec.Unmarshal(wire, &out); err != nil || !reflect.DeepEqual(out, event{avro.Union{"long", int64(1)}, &avro.Union{"string", "x"}, avro.Union{"long", int64(2)}}) {
		t.Fatalf("event read back as %+v, %v", out, err)
	}

	// Names that select no branch, or ambiguous ones, are errors.
	foos := codecFor(t, `[{"type":"record","name":"Foo","namespace":"a","fields":[{"name":"x","type":"int"}]},
		{"type":"record","name":"Foo","namespace":"b","fields":[{"name":"x","type":"int"}]}]`)
	if _, err := foos.Marshal(avro.Union{Type: "b.Foo", Value: map[string]any{"x": 1}}); err != nil {
		t.Fatal(err)
	}
	cycle := &avro.Union{Type: "long"}
	cycle.Value = cycle
	for _, tc := range []struct {
		c     codec.Codec
		value any
	}{
		{c, avro.Union{Type: "boolean", Value: true}},
		{c, avro.Union{Type: "long", Value: "x"}},
		{c, avro.Union{Type: "int"}},
		{foos, avro.Union{Type: "Foo", Value: map[string]any{"x": 1}}},
		{codecFor(t, `"long"`), avro.Union{Type: "int", Value: 1}},
		{codecFor(t, `{"type":"fixed","name":"ns.F","size":1}`), avro.Union{Type: "G", Value: []byte{1}}},
	} {
		if _, err := tc.c.Marshal(tc.value); !errors.Is(err, codec.ErrUnsupportedType) {
			t.Errorf("Marshal(%+v) = %v", tc.value, err)
		}
	}
	if _, err := codecFor(t, `"long"`).Marshal(cycle); err == nil {
		t.Error("encoded a Union that holds itself")
	}
	if _, err := codecFor(t, `{"type":"fixed","name":"ns.F","size":1}`).Marshal(avro.Union{Type: "F", Value: []byte{1}}); err != nil {
		t.Error(err)
	}
}

var overflowingBlocks = []byte{2, 0xfe, 0xff, 0xff, 0xff, 0xff, 0xff, 0xff, 0xff, 0xff, 1, 0}

func TestZeroWidthBlockOverflow(t *testing.T) {
	c := codecFor(t, `{"type":"array","items":"null"}`)
	if err := c.Unmarshal(overflowingBlocks, new(any)); err == nil || !strings.Contains(err.Error(), "limit") {
		t.Fatalf("expected collection limit, got %v", err)
	}
}

func FuzzZeroWidthBlocks(f *testing.F) {
	c, err := avro.New(avro.Config{Schema: `{"type":"array","items":"null"}`})
	if err != nil {
		f.Fatal(err)
	}
	f.Add(overflowingBlocks)
	f.Add([]byte{2, 0})
	f.Fuzz(func(t *testing.T, data []byte) { _ = c.Unmarshal(data, new(any)) })
}

func TestAssignmentBudget(t *testing.T) {
	type wide struct{ Padding [600 << 10]byte }
	for _, tc := range []struct {
		schema string
		wire   []byte
		dst    any
	}{
		{`{"type":"array","items":{"type":"record","name":"R","fields":[]}}`, []byte{4, 0}, new([]wide)},
		{`{"type":"map","values":{"type":"record","name":"R","fields":[]}}`, []byte{4, 2, 'a', 2, 'b', 0}, new(map[string]wide)},
	} {
		if err := codecFor(t, tc.schema).Unmarshal(tc.wire, tc.dst); !errors.Is(err, codec.ErrMalformed) {
			t.Errorf("accepted %s: %v", tc.schema, err)
		}
		c, err := avro.New(avro.Config{Schema: tc.schema, BudgetMultiplier: 1 << 20})
		if err != nil {
			t.Fatal(err)
		}
		if err := c.Unmarshal(tc.wire, tc.dst); err != nil {
			t.Fatal(err)
		}
	}
}

func TestTimeMicrosRange(t *testing.T) {
	if _, err := avro.New(avro.Config{Schema: `{"type":"record","name":"R","fields":[{"name":"time","type":{"type":"long","logicalType":"time-micros"},"default":9223372036854775807}]}`}); err == nil {
		t.Fatal("overflowing default")
	}

	raw := codecFor(t, `"long"`)
	c := codecFor(t, `{"type":"long","logicalType":"time-micros"}`)
	for _, v := range []int64{math.MinInt64, math.MaxInt64} {
		data, err := raw.Marshal(v)
		if err != nil {
			t.Fatal(err)
		}
		for _, dst := range []any{new(any), new(time.Duration)} {
			if err := c.Unmarshal(data, dst); !errors.Is(err, codec.ErrMalformed) {
				t.Errorf("accepted %d: %v", v, err)
			}
		}
	}
}
