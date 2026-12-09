package avro_test

import (
	"bytes"
	"errors"
	"fmt"
	"math"
	"strconv"
	"sync"
	"testing"

	"github.com/luminyra/codec"
	"github.com/luminyra/codec/avro"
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

func TestMapEntryLimit(t *testing.T) {
	c := mustCodec(t, avro.Config{Schema: `{"type":"map","values":"long"}`})
	orderCounts := make(map[string]int64, 10_001)
	for i := range 10_000 {
		orderCounts[strconv.Itoa(i)] = int64(i)
	}
	for _, atLimit := range []bool{true, false} {
		if !atLimit {
			orderCounts["extra"] = 1
		}
		wire, err := c.Marshal(orderCounts)
		if err != nil {
			t.Fatal(err)
		}
		var got map[string]int64
		err = c.Unmarshal(wire, &got)
		if atLimit && (err != nil || len(got) != len(orderCounts)) {
			t.Fatalf("map at limit: %d entries, %v", len(got), err)
		}
		if !atLimit && err == nil {
			t.Fatal("accepted a map with more than 10,000 entries")
		}
	}
}
