package parquet_test

import (
	"bytes"
	"errors"
	"io"
	"reflect"
	"runtime"
	"slices"
	"testing"

	"github.com/luminyra/codec"
	"github.com/luminyra/codec/parquet"
)

type order struct {
	ID    int64  `parquet:"order_id"`
	Item  string `parquet:"sku"`
	Units int32  `parquet:"units"`
}

func TestCodecProjection(t *testing.T) {
	if got := parquet.Codec.ContentType(); got != "application/vnd.apache.parquet" {
		t.Fatal(got)
	}
	orders := []order{{1, "tea", 2}, {2, "cup", 4}}
	data, err := parquet.Codec.Marshal(orders)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.HasPrefix(data, []byte("PAR1")) || !bytes.HasSuffix(data, []byte("PAR1")) {
		t.Fatal("Parquet magic missing")
	}
	var got []order
	if err := parquet.Codec.Unmarshal(data, &got); err != nil || !slices.Equal(got, orders) {
		t.Fatalf("round trip = %v, %v", got, err)
	}
	type item struct {
		Quantity int32 `parquet:"units"`
		Order    int64 `parquet:"order_id"`
	}
	want := []item{{2, 1}, {4, 2}}
	var projected []item
	if err := parquet.Codec.Unmarshal(data, &projected); err != nil || !slices.Equal(projected, want) {
		t.Fatalf("projected = %v, %v", projected, err)
	}
	r, err := parquet.NewReader[item](bytes.NewReader(data), int64(len(data)))
	if err != nil {
		t.Fatal(err)
	}
	defer r.Close()
	batch := make([]item, 3)
	n, err := r.Read(batch)
	if (err != nil && !errors.Is(err, io.EOF)) || !slices.Equal(batch[:n], want) {
		t.Fatalf("stream projection = %v, %v", batch[:n], err)
	}
	for _, empty := range [][]order{nil, {}} {
		data, err := parquet.Codec.Marshal(empty)
		if err != nil {
			t.Fatal(err)
		}
		if err := parquet.Codec.Unmarshal(data, &got); err != nil || len(got) != 0 {
			t.Fatalf("empty file = %v, %v", got, err)
		}
	}
	pointers := []*order{&orders[0], &orders[1]}
	data, err = parquet.Codec.Marshal(pointers)
	if err != nil {
		t.Fatal(err)
	}
	var ptrs []*order
	if err := parquet.Codec.Unmarshal(data, &ptrs); err != nil || !reflect.DeepEqual(ptrs, pointers) {
		t.Fatalf("pointer rows = %v, %v", ptrs, err)
	}
}

func TestConfigAndGrouping(t *testing.T) {
	type id struct{ ID int64 }
	for _, tc := range []struct {
		cfg         parquet.WriterConfig
		groupSize   int
		compression int32 // Parquet CompressionCodec: 0 uncompressed, 1 Snappy, 2 Gzip
	}{
		{parquet.WriterConfig{}, 128 * 1024, 1},
		{parquet.WriterConfig{RowGroupSize: 9, Compression: parquet.Uncompressed}, 9, 0},
		{parquet.WriterConfig{RowGroupSize: 5, Compression: parquet.Gzip}, 5, 2},
	} {
		var out bytes.Buffer
		w := newWriter[id](t, &out, tc.cfg)
		rows := make([]id, tc.groupSize+3)
		for i := range rows {
			rows[i].ID = int64(i)
		}
		if n, err := w.Write(rows); err != nil || n != len(rows) {
			t.Fatalf("Write = %d, %v", n, err)
		}
		if err := w.Close(); err != nil {
			t.Fatal(err)
		}
		groups, codecs, err := parquet.Layout(out.Bytes())
		if err != nil {
			t.Fatal(err)
		}
		if len(groups) != 2 || int(groups[0]) != tc.groupSize || groups[1] != 3 {
			t.Fatalf("row groups = %v, want %d and 3", groups, tc.groupSize)
		}
		if codecs[0] != tc.compression {
			t.Fatalf("column compression = %d, want %d", codecs[0], tc.compression)
		}
		var got []id
		if err := parquet.Codec.Unmarshal(out.Bytes(), &got); err != nil || !slices.Equal(got, rows) {
			t.Fatalf("round trip = %d rows, %v", len(got), err)
		}
	}
}

func TestErrors(t *testing.T) {
	type invalidTag struct {
		ID int64 `parquet:"id,not-an-option"`
	}
	for _, value := range []any{nil, 42, []int{1}, []struct{}{}, []*order{nil}, []invalidTag{}, []**order{}} {
		if _, err := parquet.Codec.Marshal(value); !errors.Is(err, codec.ErrUnsupportedType) {
			t.Errorf("Marshal(%T) = %v", value, err)
		}
	}
	var numbers []int
	for _, dest := range []any{nil, (*[]order)(nil), new(int), numbers, &numbers} {
		if err := parquet.Codec.Unmarshal(nil, dest); !errors.Is(err, codec.ErrUnsupportedType) {
			t.Errorf("Unmarshal into %T = %v", dest, err)
		}
	}
	if err := parquet.Codec.Unmarshal([]byte("no footer"), new([]order)); err == nil {
		t.Fatal("accepted invalid file")
	}
	if _, err := parquet.NewReader[int](bytes.NewReader(nil), 0); !errors.Is(err, codec.ErrUnsupportedType) {
		t.Fatal(err)
	}
	for _, size := range []int64{-1, 4} {
		if _, err := parquet.NewReader[order](bytes.NewReader(nil), size); err == nil {
			t.Fatal("accepted invalid size or file")
		}
	}
	for _, cfg := range []struct {
		out io.Writer
		cfg parquet.WriterConfig
	}{
		{nil, parquet.WriterConfig{}},
		{io.Discard, parquet.WriterConfig{RowGroupSize: -1}},
		{io.Discard, parquet.WriterConfig{Compression: 9}},
	} {
		if w, err := parquet.NewWriter[order](cfg.out, cfg.cfg); w != nil || err == nil {
			t.Fatalf("NewWriter(%v, %+v) succeeded", cfg.out, cfg.cfg)
		}
	}
	if w, err := parquet.NewWriter[int](io.Discard, parquet.WriterConfig{}); w != nil || !errors.Is(err, codec.ErrUnsupportedType) {
		t.Fatal(err)
	}
}

func TestPointerStream(t *testing.T) {
	var file bytes.Buffer
	w := newWriter[*order](t, &file, parquet.WriterConfig{})
	rows := []*order{{12, "tea", 2}}
	if n, err := w.Write(append(slices.Clone(rows), nil)); n != 0 || !errors.Is(err, codec.ErrUnsupportedType) {
		t.Fatalf("nil row Write = %d, %v", n, err)
	}
	if n, err := w.Write(rows); n != len(rows) || err != nil {
		t.Fatalf("Write = %d, %v", n, err)
	}
	if err := w.Close(); err != nil {
		t.Fatal(err)
	}
	r, err := parquet.NewReader[*order](bytes.NewReader(file.Bytes()), int64(file.Len()))
	if err != nil {
		t.Fatal(err)
	}
	defer r.Close()
	got := make([]*order, 2)
	n, err := r.Read(got)
	if (err != nil && !errors.Is(err, io.EOF)) || !reflect.DeepEqual(got[:n], rows) {
		t.Fatalf("Read = %v, %v", got[:n], err)
	}
}

func TestMillionRowsBounded(t *testing.T) {
	const total, groupSize, batchSize = 1_000_000, 8192, 512
	type shipment struct {
		ID    int64
		Label [256]byte
	}
	cfg := parquet.WriterConfig{RowGroupSize: groupSize, Compression: parquet.Uncompressed}
	// Discard the output to measure the writer's live heap independently of file size.
	w := newWriter[shipment](t, io.Discard, cfg)
	batch := make([]shipment, batchSize)
	for i := range batch {
		for j := range batch[i].Label {
			batch[i].Label[j] = byte(i + j)
		}
	}
	liveHeap := func() int64 {
		runtime.GC()
		var stats runtime.MemStats
		runtime.ReadMemStats(&stats)
		return int64(stats.HeapAlloc)
	}
	// Run two collections before sampling to retire compression buffers that
	// earlier tests may have left in sync.Pool's victim cache.
	runtime.GC()
	base := liveHeap()
	var peak int64
	for written := 0; written < total; {
		next := batch[:min(batchSize, total-written)]
		for i := range next {
			next[i].ID = int64(written + i)
		}
		n, err := w.Write(next)
		if err != nil || n != len(next) {
			t.Fatalf("write after %d rows = %d, %v", written, n, err)
		}
		written += n
		// Sample near a full group early, throughout the file and before closing.
		if written == groupSize || written%(16*groupSize) == 0 || written == total {
			peak = max(peak, liveHeap()-base)
		}
	}
	if err := w.Close(); err != nil {
		t.Fatal(err)
	}
	groupBytes := int64(groupSize) * int64(reflect.TypeFor[shipment]().Size())
	t.Logf("%d rows, %d rows/group: peak sampled live heap above baseline %d bytes; raw row group %d bytes", total, groupSize, peak, groupBytes)
	// Allow column pages, encoding scratch space, and the compact row-group index.
	if peak > 8*groupBytes {
		t.Fatalf("live heap grew past eight row groups (%d bytes)", 8*groupBytes)
	}
}

func newWriter[T any](t testing.TB, out io.Writer, cfg parquet.WriterConfig) *parquet.Writer[T] {
	t.Helper()
	w, err := parquet.NewWriter[T](out, cfg)
	if err != nil {
		t.Fatal(err)
	}
	return w
}
