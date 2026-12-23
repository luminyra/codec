package avro_test

import (
	"bytes"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"math"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"testing"

	"github.com/luminyra/codec"
	"github.com/luminyra/codec/avro"
	"github.com/luminyra/codec/internal/limit"
)

const (
	oldSchema = `{"type":"record","name":"Order","fields":[{"name":"id","type":"long"}]}`
	newSchema = `{"type":"record","name":"Order","fields":[
		{"name":"currency","type":"string","default":"EUR"},
		{"name":"id","type":"long"},
		{"name":"quantity","type":"int","default":7}]}`
)

type oldOrder struct {
	ID int64 `avro:"id"`
}

type newOrder struct {
	ID       int64  `avro:"id"`
	Quantity int    `avro:"quantity"`
	Currency string `avro:"currency"`
}

func mustCodec(t *testing.T, cfg avro.Config) codec.Codec {
	t.Helper()
	c, err := avro.New(cfg)
	if err != nil {
		t.Fatal(err)
	}
	return c
}

func TestWriterReaderEvolution(t *testing.T) {
	for _, id := range []int{0, 123} {
		t.Run(fmt.Sprint(id), func(t *testing.T) {
			upgrade := mustCodec(t, avro.Config{Schema: oldSchema, ReaderSchema: newSchema, SchemaID: id})
			oldWire, err := upgrade.Marshal(oldOrder{ID: 27})
			if err != nil {
				t.Fatal(err)
			}
			var current newOrder
			want := newOrder{ID: 27, Quantity: 7, Currency: "EUR"}
			if err := upgrade.Unmarshal(oldWire, &current); err != nil || current != want {
				t.Fatalf("upgraded = %#v, %v; want %#v", current, err, want)
			}
			downgrade := mustCodec(t, avro.Config{Schema: newSchema, ReaderSchema: oldSchema, SchemaID: id})
			newWire, err := downgrade.Marshal(newOrder{ID: 9, Currency: "USD", Quantity: 3})
			if err != nil {
				t.Fatal(err)
			}
			var old oldOrder
			if err := downgrade.Unmarshal(newWire, &old); err != nil || old.ID != 9 {
				t.Fatalf("downgraded = %#v, %v", old, err)
			}
		})
	}
}

func TestConfluentWire(t *testing.T) {
	c := mustCodec(t, avro.Config{Schema: oldSchema, ReaderSchema: oldSchema, SchemaID: 0x01020304})
	wire, err := c.Marshal(oldOrder{27})
	want := []byte{0, 1, 2, 3, 4, 0x36}
	if err != nil || !bytes.Equal(wire, want) || c.ContentType() != "application/avro" {
		t.Fatalf("got %x, %v (%q)", wire, err, c.ContentType())
	}
	var dst oldOrder
	if err := c.Unmarshal(want, &dst); err != nil || dst.ID != 27 {
		t.Fatalf("decoded = %#v, %v", dst, err)
	}
	for _, invalid := range [][]byte{
		{0, 1, 2, 3}, {1, 1, 2, 3, 4, 0x36}, {0, 1, 2, 3, 5, 0x36},
		{0, 1, 2, 3, 4, 0x80}, {0, 1, 2, 3, 4}, {0, 1, 2, 3, 4, 0, 0},
	} {
		if err := c.Unmarshal(invalid, &dst); err == nil {
			t.Fatalf("accepted %x", invalid)
		}
	}
	for _, invalid := range []any{nil, oldOrder{}, (*oldOrder)(nil)} {
		if err := c.Unmarshal(want, invalid); !errors.Is(err, codec.ErrUnsupportedType) {
			t.Fatalf("destination %T: %v", invalid, err)
		}
	}
	if _, err := c.Marshal(struct{}{}); err == nil {
		t.Fatal("encoded a record missing a required field")
	}
}

func TestInvalidSchemas(t *testing.T) {
	configs := []avro.Config{
		{}, {Schema: "broken"}, {Schema: `"missing"`}, {Schema: oldSchema, ReaderSchema: "["},
		{Schema: oldSchema, ReaderSchema: `"string"`}, {Schema: oldSchema, SchemaID: -1},
	}
	if ^uint(0) > math.MaxUint32 {
		oversize := uint64(math.MaxUint32) + 1
		configs = append(configs, avro.Config{Schema: oldSchema, SchemaID: int(oversize)})
	}
	for _, cfg := range configs {
		if _, err := avro.New(cfg); err == nil {
			t.Fatalf("accepted %#v", cfg)
		}
	}
}

func TestConcurrentCodec(t *testing.T) {
	c := mustCodec(t, avro.Config{Schema: oldSchema, ReaderSchema: newSchema, SchemaID: 7})
	var workers sync.WaitGroup
	for i := range 32 {
		workers.Go(func() {
			wire, err := c.Marshal(oldOrder{int64(i)})
			if err != nil {
				t.Error(err)
				return
			}
			var dst newOrder
			if err := c.Unmarshal(wire, &dst); err != nil || dst.ID != int64(i) || dst.Quantity != 7 {
				t.Errorf("got %#v, %v", dst, err)
			}
		})
	}
	workers.Wait()
}

// Maps of any size round-trip, since each entry occupies input bytes. Only
// arrays of zero-width items have a count limit, applied in both directions.
func TestCollectionLimits(t *testing.T) {
	c := mustCodec(t, avro.Config{Schema: `{"type":"map","values":"long"}`})
	orderCounts := make(map[string]int64, 20_000)
	for i := range 20_000 {
		orderCounts[strconv.Itoa(i)] = int64(i)
	}
	wire, err := c.Marshal(orderCounts)
	if err != nil {
		t.Fatal(err)
	}
	var got map[string]int64
	if err := c.Unmarshal(wire, &got); err != nil || len(got) != len(orderCounts) {
		t.Fatalf("map of 20,000 entries: %d entries, %v", len(got), err)
	}
	// A block may not claim more entries than bytes remain.
	if err := c.Unmarshal([]byte{0xfe, 0xff, 0x03, 0}, &got); !errors.Is(err, codec.ErrMalformed) || !strings.Contains(err.Error(), "exceeds the input") {
		t.Fatalf("oversized map block: %v", err)
	}

	for _, tc := range []struct{ max, items int }{{0, 10_000}, {3, 3}} {
		nulls := mustCodec(t, avro.Config{Schema: `{"type":"array","items":"null"}`, MaxCollection: tc.max})
		wire, err := nulls.Marshal(make([]any, tc.items))
		if err != nil {
			t.Fatal(err)
		}
		var items []any
		if err := nulls.Unmarshal(wire, &items); err != nil || len(items) != tc.items {
			t.Fatalf("%d nulls: %d, %v", tc.items, len(items), err)
		}
		if _, err := nulls.Marshal(make([]any, tc.items+1)); err == nil || !strings.Contains(err.Error(), "limit") {
			t.Fatalf("encoded %d nulls: %v", tc.items+1, err)
		}
		over := append([]byte{byte(2 * (tc.items + 1))}, 0)
		if tc.items+1 > 63 {
			over = []byte{0xa2, 0x9c, 0x01, 0} // 10,001 items
		}
		if err := nulls.Unmarshal(over, &items); !errors.Is(err, codec.ErrMalformed) || !strings.Contains(err.Error(), "limit") {
			t.Fatalf("decoded %d nulls: %v", tc.items+1, err)
		}
	}
	if _, err := avro.New(avro.Config{Schema: `"null"`, MaxCollection: -1}); err == nil {
		t.Fatal("accepted a negative MaxCollection")
	}
}

// A recursive schema lets every byte open another record. Decoding and
// encoding stop at 512 levels with an error instead of exhausting the stack.
func TestNestingLimit(t *testing.T) {
	c := mustCodec(t, avro.Config{Schema: `{"type":"record","name":"R","fields":[{"name":"next","type":["null","R"]}]}`})
	type node struct {
		Next *node `avro:"next"`
	}
	nested := func(records int) []byte {
		return append(bytes.Repeat([]byte{2}, records-1), 0)
	}
	var generic any
	var typed node
	if err := c.Unmarshal(nested(512), &generic); err != nil {
		t.Fatalf("512 levels into any: %v", err)
	}
	if err := c.Unmarshal(nested(512), &typed); err != nil {
		t.Fatalf("512 levels into a struct: %v", err)
	}
	if wire, err := c.Marshal(typed); err != nil || !bytes.Equal(wire, nested(512)) {
		t.Fatalf("re-encode 512 levels: %v", err)
	}
	for _, n := range []int{513, 400_000} {
		err := c.Unmarshal(nested(n), &generic)
		if err == nil || !strings.Contains(err.Error(), "nesting exceeds 512 levels") {
			t.Fatalf("%d levels: %v", n, err)
		}
	}

	// Cyclic Go values hit the same limit when encoding.
	cycle := map[string]any{}
	cycle["next"] = cycle
	list := &node{}
	list.Next = list
	var self any
	self = &self
	for _, v := range []any{cycle, list, self} {
		if _, err := c.Marshal(v); err == nil || !strings.Contains(err.Error(), "nesting exceeds") {
			t.Fatalf("encoded cyclic %T: %v", v, err)
		}
	}

	// A self-referential pointer type is bounded while assigning.
	type ptr *ptr
	var p ptr
	if err := mustCodec(t, avro.Config{Schema: `"int"`}).Unmarshal([]byte{2}, &p); err == nil {
		t.Fatal("assigned through an endless pointer type")
	}
}

// A truncated deep payload reports the field path once, with the offset where
// decoding stopped, instead of formatting the message again at every level.
func TestTruncatedFieldPath(t *testing.T) {
	c := mustCodec(t, avro.Config{Schema: `{"type":"record","name":"R","fields":[
		{"name":"id","type":"long"},{"name":"next","type":["null","R"]}]}`})
	err := c.Unmarshal([]byte{2, 2, 4, 2}, new(any))
	if !errors.Is(err, io.ErrUnexpectedEOF) {
		t.Fatalf("got %v", err)
	}
	if want := "avro: unexpected EOF (field R.next > R.next > R.id at byte 4)"; err.Error() != want {
		t.Fatalf("got %q, want %q", err, want)
	}
	long := bytes.Repeat([]byte{2, 2}, 10_000)
	allocs := testing.AllocsPerRun(5, func() {
		if err := c.Unmarshal(long, new(any)); err == nil || len(err.Error()) > 10_000 {
			t.Fatalf("got %d-byte error", len(err.Error()))
		}
	})
	if allocs > 10_000 {
		t.Fatalf("%v allocations for a truncated payload", allocs)
	}
	// Encoding failures name the path the same way.
	flat := mustCodec(t, avro.Config{Schema: `{"type":"record","name":"R","fields":[
		{"name":"s","type":{"type":"record","name":"S","fields":[{"name":"id","type":"long"}]}}]}`})
	_, err = flat.Marshal(map[string]any{"s": map[string]any{"id": "x"}})
	if err == nil || err.Error() != "avro: cannot encode string as long: codec: unsupported type (field R.s > S.id)" {
		t.Fatalf("got %v", err)
	}
}

// TestGenericTreeBudget checks that the generic values built before
// assignment count against an allocation bound: 1 MiB of one-boolean records
// once allocated over 400 MB.
func TestGenericTreeBudget(t *testing.T) {
	const n = 1 << 20
	schema := `{"type":"array","items":{"type":"record","name":"R","fields":[{"name":"b","type":"boolean"}]}}`
	data := binary.AppendVarint(nil, n)
	data = append(data, bytes.Repeat([]byte{1}, n)...)
	data = append(data, 0)
	type rec struct {
		B bool `avro:"b"`
	}
	c := mustCodec(t, avro.Config{Schema: schema})
	var before, after runtime.MemStats
	runtime.ReadMemStats(&before)
	var out []rec
	err := c.Unmarshal(data, &out)
	runtime.ReadMemStats(&after)
	if !errors.Is(err, limit.ErrExceeded) || !errors.Is(err, codec.ErrMalformed) {
		t.Fatalf("Unmarshal = %v, want the allocation limit", err)
	}
	if alloc := after.TotalAlloc - before.TotalAlloc; alloc > 128<<20 {
		t.Errorf("allocated %d MB for %d bytes of input", alloc>>20, len(data))
	}
	big := mustCodec(t, avro.Config{Schema: schema, BudgetMultiplier: 1024})
	if err := big.Unmarshal(data, &out); err != nil || len(out) != n || !out[n-1].B {
		t.Fatalf("Unmarshal with a larger budget = %v, %d items", err, len(out))
	}
}

// A pair of schemas found incompatible in one branch of a union is still
// incompatible where it stands alone, and so are the pairs that were taken
// for compatible while it was under way.
func TestIncompatiblePairIsRemembered(t *testing.T) {
	record := func(first, second string) string {
		return `{"type":"record","name":"R","fields":[{"name":"a","type":` + first + `},{"name":"b","type":` + second + `}]}`
	}
	x := func(typ string) string {
		return `{"type":"record","name":"X","fields":[{"name":"v","type":"` + typ + `"}]}`
	}
	// X holds a list of Y, which refers back to X, before the field that differs.
	loop := func(typ string) string {
		return `{"type":"record","name":"X","fields":[{"name":"y","type":{"type":"array","items":
			{"type":"record","name":"Y","fields":[{"name":"x","type":"X"}]}}},{"name":"v","type":"` + typ + `"}]}`
	}
	for name, tc := range map[string]struct {
		writer, reader string
		want           string
	}{
		"same pair":      {record(`[`+x("string")+`,"null"]`, `"X"`), record(`[`+x("long")+`,"null"]`, `"X"`), "field R.b: field X.v"},
		"pair inside it": {record(`[`+loop("string")+`,"null"]`, `"Y"`), record(`[`+loop("long")+`,"null"]`, `"Y"`), "field R.b: field Y.x: field X.v"},
		"compatible":     {record(`[`+loop("int")+`,"null"]`, `"X"`), record(`[`+loop("long")+`,"null"]`, `"X"`), ""},
	} {
		_, err := avro.New(avro.Config{Schema: tc.writer, ReaderSchema: tc.reader})
		if tc.want == "" && err != nil || tc.want != "" && (err == nil || !strings.Contains(err.Error(), tc.want)) {
			t.Errorf("%s: got %v, want %q", name, err, tc.want)
		}
	}
}
