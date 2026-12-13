package parquet_test

import (
	"bytes"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"math"
	"os"
	"reflect"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/luminyra/codec"
	"github.com/luminyra/codec/parquet"
)

// The files in testdata were written by parquet-go v0.33.0, an independent
// implementation, with 300 rows in row groups of 128 and 256-byte pages:
// v1-snappy.parquet uses version 1 data pages and Snappy, v2-gzip.parquet
// version 2 data pages and Gzip. Columns use dictionary (cat, note), delta
// binary (id, small), delta byte array (name), byte stream split (ratio) and
// plain encodings. tags is a repeated column and inner a nested group.
type fixtureRow struct {
	ID    int64     `parquet:"id"`
	Small int32     `parquet:"small"`
	Cat   string    `parquet:"cat"`
	Name  string    `parquet:"name"`
	Blob  []byte    `parquet:"blob"`
	Ratio float64   `parquet:"ratio"`
	Score float32   `parquet:"score"`
	OK    bool      `parquet:"ok"`
	At    time.Time `parquet:"at"`
	Note  *string   `parquet:"note"`
}

func expectedFixture(i int) fixtureRow {
	r := fixtureRow{
		ID: int64(i)*1000 - 5, Small: int32(i % 17), Cat: fmt.Sprintf("c%d", i%4), Name: fmt.Sprintf("customer-%05d", i),
		Blob: []byte{byte(i)}, Ratio: float64(i) / 8, Score: float32(i) / 2, OK: i%2 == 1,
		At: time.UnixMilli(1765000000000 + int64(i)*60000).UTC(),
	}
	if i%3 != 0 {
		s := fmt.Sprintf("n%d", i%5)
		r.Note = &s
	}
	return r
}

func TestReadFilesFromAnotherWriter(t *testing.T) {
	for _, name := range []string{"v1-snappy.parquet", "v2-gzip.parquet"} {
		t.Run(name, func(t *testing.T) {
			data, err := os.ReadFile("testdata/" + name)
			if err != nil {
				t.Fatal(err)
			}
			var rows []fixtureRow
			if err := parquet.Codec.Unmarshal(data, &rows); err != nil {
				t.Fatal(err)
			}
			if len(rows) != 300 {
				t.Fatalf("read %d rows", len(rows))
			}
			for i, got := range rows {
				if want := expectedFixture(i); !reflect.DeepEqual(got, want) {
					t.Fatalf("row %d = %+v, want %+v", i, got, want)
				}
			}
			// Requesting the repeated or nested column is an error; an absent
			// optional column reads as nil.
			type tagged struct {
				Tags string `parquet:"tags"`
			}
			type nested struct {
				Inner int32 `parquet:"inner"`
			}
			if err := parquet.Codec.Unmarshal(data, new([]tagged)); err == nil {
				t.Error("read a repeated column")
			}
			if err := parquet.Codec.Unmarshal(data, new([]nested)); err == nil {
				t.Error("read a nested group")
			}
			type extra struct {
				ID      int64   `parquet:"id"`
				Missing *string `parquet:"missing"`
			}
			var ex []extra
			if err := parquet.Codec.Unmarshal(data, &ex); err != nil || len(ex) != 300 || ex[299].ID != 298995 || ex[0].Missing != nil {
				t.Fatalf("absent optional column: %d rows, %v", len(ex), err)
			}
		})
	}
}

type allTypes struct {
	B    bool          `parquet:"b"`
	I    int           `parquet:"i"`
	I8   int8          `parquet:"i8"`
	I16  int16         `parquet:"i16"`
	I32  int32         `parquet:"i32"`
	I64  int64         `parquet:"i64"`
	U    uint          `parquet:"u"`
	U8   uint8         `parquet:"u8"`
	U16  uint16        `parquet:"u16"`
	U32  uint32        `parquet:"u32"`
	U64  uint64        `parquet:"u64"`
	F32  float32       `parquet:"f32"`
	F64  float64       `parquet:"f64"`
	S    string        `parquet:"s"`
	Raw  []byte        `parquet:"raw"`
	Fix  [3]byte       `parquet:"fix"`
	Dur  time.Duration `parquet:"dur"`
	At   time.Time     `parquet:"at"`
	Ms   time.Time     `parquet:"ms,timestamp(millisecond)"`
	Ns   time.Time     `parquet:"ns,timestamp(nanosecond)"`
	Us   time.Time     `parquet:"us,timestamp(microsecond)"`
	Day  time.Time     `parquet:"day,date"`
	OB   *bool         `parquet:"ob"`
	OS   *string       `parquet:"os"`
	OAt  *time.Time    `parquet:"oat"`
	Skip string        `parquet:"-"`
	Name string
	priv int
}

func sampleRows(n int) []allTypes {
	base := time.Date(2026, 12, 7, 10, 11, 12, 123456789, time.UTC)
	rows := make([]allTypes, n)
	for i := range rows {
		b, s, at := i%2 == 0, strings.Repeat("x", i%5), base.Add(time.Duration(i)*time.Minute).Truncate(time.Microsecond)
		rows[i] = allTypes{
			B: i%3 == 0, I: -i, I8: int8(i - 128), I16: int16(-i * 100), I32: math.MinInt32 + int32(i), I64: math.MaxInt64 - int64(i),
			U: uint(i), U8: uint8(255 - i%256), U16: math.MaxUint16, U32: math.MaxUint32 - uint32(i), U64: math.MaxUint64 - uint64(i),
			F32: float32(i) / 4, F64: -float64(i) / 3, S: fmt.Sprintf("订单-%d", i), Raw: []byte{byte(i), 0}, Fix: [3]byte{1, byte(i), 3},
			Dur: time.Duration(i) * time.Second, At: base.Truncate(time.Microsecond), Ms: base.Truncate(time.Millisecond),
			Ns: base.Add(time.Duration(i)), Us: base.Truncate(time.Microsecond), Day: time.Date(1969, 12, 31-i%3, 0, 0, 0, 0, time.UTC),
			Name: "n",
		}
		if i%4 != 0 {
			rows[i].OB, rows[i].OS, rows[i].OAt = &b, &s, &at
		}
	}
	return rows
}

func TestAllTypesRoundTrip(t *testing.T) {
	for _, c := range []parquet.Compression{parquet.Snappy, parquet.Gzip, parquet.Uncompressed} {
		in := sampleRows(500)
		var buf bytes.Buffer
		w := newWriter[allTypes](t, &buf, parquet.WriterConfig{Compression: c, RowGroupSize: 64})
		for i := 0; i < len(in); i += 100 {
			if n, err := w.Write(in[i : i+100]); err != nil || n != 100 {
				t.Fatalf("Write = %d, %v", n, err)
			}
		}
		if err := w.Close(); err != nil {
			t.Fatal(err)
		}
		if err := w.Close(); err == nil {
			t.Fatal("closed twice")
		}
		var out []allTypes
		if err := parquet.Codec.Unmarshal(buf.Bytes(), &out); err != nil {
			t.Fatal(err)
		}
		for i := range in {
			in[i].Skip = ""
			if !reflect.DeepEqual(out[i], in[i]) {
				t.Fatalf("compression %d row %d\n got %+v\nwant %+v", c, i, out[i], in[i])
			}
		}
	}
}

func TestProjectionConversions(t *testing.T) {
	data, err := parquet.Codec.Marshal(sampleRows(10))
	if err != nil {
		t.Fatal(err)
	}
	// Integers widen, floats widen, fixed and byte arrays fill strings and
	// slices, and values out of the destination's range fail when read.
	type wide struct {
		I8  int64   `parquet:"i8"`
		U8  int     `parquet:"u8"`
		U32 uint64  `parquet:"u32"`
		F32 float64 `parquet:"f32"`
		Fix string  `parquet:"fix"`
		Raw string  `parquet:"raw"`
		S   []byte  `parquet:"s"`
		Ns  *int64  `parquet:"ns"`
		Day int32   `parquet:"day"`
	}
	var got []wide
	if err := parquet.Codec.Unmarshal(data, &got); err != nil {
		t.Fatal(err)
	}
	if got[1].I8 != -127 || got[1].U8 != 254 || got[1].U32 != math.MaxUint32-1 || got[1].F32 != 0.25 || got[1].Fix != "\x01\x01\x03" || got[1].Day != -2 || *got[1].Ns == 0 {
		t.Fatalf("got %+v", got[1])
	}
	for _, dst := range []any{
		new([]struct {
			V int8 `parquet:"i32"`
		}),
		new([]struct {
			V uint32 `parquet:"i8"`
		}),
		new([]struct {
			V int64 `parquet:"u64"`
		}),
		new([]struct {
			V uint8 `parquet:"u16"`
		}),
		new([]struct {
			V bool `parquet:"ob"`
		}),
	} {
		if err := parquet.Codec.Unmarshal(data, dst); err == nil {
			t.Errorf("Unmarshal into %T succeeded", dst)
		}
	}
	for _, dst := range []any{
		new([]struct {
			V string `parquet:"i32"`
		}),
		new([]struct {
			V float32 `parquet:"f64"`
		}),
		new([]struct {
			V time.Time `parquet:"i64"`
		}),
		new([]struct {
			V bool `parquet:"s"`
		}),
		new([]struct {
			V [2]byte `parquet:"fix"`
		}),
		new([]struct {
			V int64 `parquet:"missing"`
		}),
	} {
		if err := parquet.Codec.Unmarshal(data, dst); err == nil || errors.Is(err, codec.ErrUnsupportedType) {
			t.Errorf("Unmarshal into %T = %v", dst, err)
		}
	}
}

func TestStreamingReader(t *testing.T) {
	in := sampleRows(130)
	var buf bytes.Buffer
	w := newWriter[*allTypes](t, &buf, parquet.WriterConfig{RowGroupSize: 50})
	ptrs := make([]*allTypes, len(in))
	for i := range in {
		ptrs[i] = &in[i]
	}
	if _, err := w.Write(ptrs); err != nil {
		t.Fatal(err)
	}
	if err := w.Close(); err != nil {
		t.Fatal(err)
	}
	r, err := parquet.NewReader[allTypes](bytes.NewReader(buf.Bytes()), int64(buf.Len()))
	if err != nil {
		t.Fatal(err)
	}
	defer r.Close()
	total := 0
	batch := make([]allTypes, 64)
	for {
		n, err := r.Read(batch)
		for i := range n {
			if batch[i].S != in[total+i].S {
				t.Fatalf("row %d = %q", total+i, batch[i].S)
			}
		}
		total += n
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			t.Fatal(err)
		}
	}
	if total != len(in) {
		t.Fatalf("read %d rows", total)
	}
	if n, err := r.Read(batch); n != 0 || !errors.Is(err, io.EOF) {
		t.Fatalf("read after EOF = %d, %v", n, err)
	}
}

func TestSchemaErrors(t *testing.T) {
	for _, row := range []any{
		[]struct {
			A, B int `parquet:"x"`
		}{},
		[]struct {
			L []int
		}{},
		[]struct {
			A [2]int
		}{},
		[]struct {
			M map[string]int
		}{},
		[]struct {
			T time.Time `parquet:"t,bogus"`
		}{},
		[]struct {
			unexported int
		}{},
	} {
		if _, err := parquet.Codec.Marshal(row); !errors.Is(err, codec.ErrUnsupportedType) {
			t.Errorf("Marshal(%T) = %v", row, err)
		}
	}
	if _, err := parquet.NewWriter[allTypes](io.Discard, parquet.WriterConfig{Compression: 9}); err == nil {
		t.Error("accepted unknown compression")
	}
}

type failingWriter struct{ after int }

func (f *failingWriter) Write(p []byte) (int, error) {
	if f.after <= 0 {
		return 0, errors.New("disk full")
	}
	f.after--
	return len(p), nil
}

func TestWriterErrors(t *testing.T) {
	for after := range 4 {
		w := newWriter[allTypes](t, &failingWriter{after}, parquet.WriterConfig{RowGroupSize: 2})
		_, werr := w.Write(sampleRows(3))
		if cerr := w.Close(); werr == nil && cerr == nil {
			t.Fatalf("after %d writes: no error", after)
		}
	}
}

func FuzzReader(f *testing.F) {
	for _, name := range []string{"v1-snappy.parquet", "v2-gzip.parquet"} {
		data, err := os.ReadFile("testdata/" + name)
		if err != nil {
			f.Fatal(err)
		}
		f.Add(data)
	}
	small, _ := parquet.Codec.Marshal(sampleRows(3))
	f.Add(small)
	malformed := parquet.MalformedFiles()
	for _, m := range malformed {
		f.Add(m.Data)
	}
	// A small file may declare up to the codec's limit of rows, which
	// decode one by one; a lower limit keeps each input fast.
	bounded, err := parquet.NewCodec(parquet.CodecConfig{MaxBytes: 1 << 24})
	if err != nil {
		f.Fatal(err)
	}
	f.Fuzz(func(t *testing.T, data []byte) {
		var rows []fixtureRow
		_ = bounded.Unmarshal(data, &rows)
		var all []allTypes
		_ = bounded.Unmarshal(data, &all)
		// The row types of the malformed files reach their single columns.
		for _, m := range malformed {
			_ = m.Read(data)
		}
	})
}

func TestCorruptFiles(t *testing.T) {
	good, err := os.ReadFile("testdata/v2-gzip.parquet")
	if err != nil {
		t.Fatal(err)
	}
	footer := func(n uint32) []byte {
		b := bytes.Clone(good)
		binary.LittleEndian.PutUint32(b[len(b)-8:], n)
		return b
	}
	for name, data := range map[string][]byte{
		"short":        []byte("PAR1PAR1"),
		"no head":      append([]byte("XXXX"), good[4:]...),
		"no tail":      append(bytes.Clone(good[:len(good)-4]), "XXXX"...),
		"long footer":  footer(uint32(len(good))),
		"empty footer": footer(0),
	} {
		if err := parquet.Codec.Unmarshal(data, new([]fixtureRow)); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
	// Single-byte changes must fail cleanly or decode, never panic. Every byte
	// of the footer metadata is changed, and a sample of the page data.
	meta := len(good) - 8 - int(binary.LittleEndian.Uint32(good[len(good)-8:]))
	for i := range good {
		if i < meta && i%17 != 0 {
			continue
		}
		for _, x := range []byte{0xff, 0x01} {
			bad := bytes.Clone(good)
			bad[i] ^= x
			_ = parquet.Codec.Unmarshal(bad, new([]fixtureRow))
		}
	}
	// A truncated file is reported by the io.ReaderAt.
	if _, err := parquet.NewReader[fixtureRow](bytes.NewReader(good[:len(good)/2]), int64(len(good))); err == nil {
		t.Error("accepted a file shorter than its size")
	}
}

// countingReader records the bytes requested from a file.
type countingReader struct {
	r         io.ReaderAt
	requested int64
}

func (c *countingReader) ReadAt(p []byte, off int64) (int, error) {
	c.requested += int64(len(p))
	return c.r.ReadAt(p, off)
}

// Hostile metadata and pages fail with an error before the reader allocates
// what they claim: memory follows the bytes of the file, not its headers.
func TestMalformedFiles(t *testing.T) {
	for _, m := range parquet.MalformedFiles() {
		t.Run(m.Name, func(t *testing.T) {
			var before, after runtime.MemStats
			runtime.ReadMemStats(&before)
			err := m.Read(m.Data)
			runtime.ReadMemStats(&after)
			if err == nil || !strings.Contains(err.Error(), m.Want) {
				t.Fatalf("got %v, want an error containing %q", err, m.Want)
			}
			if allocated := after.TotalAlloc - before.TotalAlloc; allocated > 16<<20 {
				t.Fatalf("allocated %d MiB for a %d-byte file", allocated>>20, len(m.Data))
			}
		})
	}
	// A chunk that claims 4 GiB is never requested from the file.
	m := parquet.MalformedFiles()[0]
	r := &countingReader{r: bytes.NewReader(m.Data)}
	rows, err := parquet.NewReader[struct{ A int64 }](r, int64(len(m.Data)))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := rows.Read(make([]struct{ A int64 }, 1)); err == nil || r.requested > int64(len(m.Data)) {
		t.Fatalf("requested %d bytes of a %d-byte file: %v", r.requested, len(m.Data), err)
	}
}

// A page can repeat a value millions of times in a few bytes, as writers do
// for constant and sparse columns. Readers expand the repeats only as rows
// use them, so memory follows the batch, and Unmarshal decodes such files up
// to its byte limit.
func TestRepeatedValues(t *testing.T) {
	seven := int64(7)
	for _, kind := range []string{"dictionary", "delta", "null"} {
		t.Run(kind, func(t *testing.T) {
			want := struct{ A *int64 }{&seven}
			if kind == "null" {
				want.A = nil
			}
			huge := parquet.RepeatedFile(kind, math.MaxInt32)
			var before, after runtime.MemStats
			runtime.ReadMemStats(&before)
			r, err := parquet.NewReader[struct{ A *int64 }](bytes.NewReader(huge), int64(len(huge)))
			if err != nil {
				t.Fatal(err)
			}
			batch := make([]struct{ A *int64 }, 1024)
			for range 4 {
				n, err := r.Read(batch)
				if n != len(batch) || err != nil {
					t.Fatalf("Read = %d, %v", n, err)
				}
				for _, row := range batch {
					if !reflect.DeepEqual(row, want) {
						t.Fatalf("row = %+v", row)
					}
				}
			}
			runtime.ReadMemStats(&after)
			if allocated := after.TotalAlloc - before.TotalAlloc; allocated > 16<<20 {
				t.Fatalf("allocated %d MiB to read 4096 rows of a %d-byte file", allocated>>20, len(huge))
			}
			err = parquet.Codec.Unmarshal(huge, new([]struct{ A *int64 }))
			if !errors.Is(err, codec.ErrMalformed) || !strings.Contains(err.Error(), "limit") {
				t.Fatalf("Unmarshal of %d rows: %v", math.MaxInt32, err)
			}

			const rows = 100_000
			var got []struct{ A *int64 }
			if err := parquet.Codec.Unmarshal(parquet.RepeatedFile(kind, rows), &got); err != nil || len(got) != rows {
				t.Fatalf("Unmarshal = %d rows, %v", len(got), err)
			}
			if !reflect.DeepEqual(got[rows-1], want) {
				t.Fatalf("last row = %+v", got[rows-1])
			}
		})
	}
}

// Files from the writer decode with the default limit of Unmarshal, however
// well they compress, and MaxBytes moves the limit.
func TestUnmarshalLimit(t *testing.T) {
	type sparse struct {
		ID    int64
		Label string
		Note  *string
		Flag  bool
	}
	const rows = 300_000 // more than a default row group
	in := make([]sparse, rows)
	for i := range in {
		in[i] = sparse{ID: int64(i), Label: "constant label"}
	}
	in[rows-1].Note = new("last")
	for _, cfg := range []parquet.WriterConfig{{Compression: parquet.Gzip}, {RowGroupSize: rows}, {Compression: parquet.Uncompressed, RowGroupSize: 1000}} {
		c, err := parquet.NewCodec(parquet.CodecConfig{Writer: cfg})
		if err != nil {
			t.Fatal(err)
		}
		data, err := c.Marshal(&in)
		if err != nil {
			t.Fatal(err)
		}
		var out []sparse
		if err := parquet.Codec.Unmarshal(data, &out); err != nil || !reflect.DeepEqual(out, in) {
			t.Fatalf("%+v: %d-byte file read as %d rows, %v", cfg, len(data), len(out), err)
		}
		// The declared rows alone exceed a small limit; a limit that the rows
		// fit but their strings do not stops while decoding.
		size := int64(reflect.TypeFor[sparse]().Size())
		for _, limit := range []int64{1 << 20, rows*size + 1000} {
			small, err := parquet.NewCodec(parquet.CodecConfig{MaxBytes: limit})
			if err != nil {
				t.Fatal(err)
			}
			if err := small.Unmarshal(data, &out); !errors.Is(err, codec.ErrMalformed) || !strings.Contains(err.Error(), "limit") {
				t.Fatalf("limit %d: %v", limit, err)
			}
		}
		roomy, _ := parquet.NewCodec(parquet.CodecConfig{MaxBytes: rows * (size + 32)})
		if err := roomy.Unmarshal(data, &out); err != nil || len(out) != rows {
			t.Fatalf("roomy limit: %d rows, %v", len(out), err)
		}
	}
	for _, cfg := range []parquet.CodecConfig{{MaxBytes: -1}, {Writer: parquet.WriterConfig{RowGroupSize: -1}}, {Writer: parquet.WriterConfig{Compression: 9}}} {
		if _, err := parquet.NewCodec(cfg); err == nil {
			t.Errorf("NewCodec(%+v) accepted", cfg)
		}
	}
	gz, _ := parquet.NewCodec(parquet.CodecConfig{Writer: parquet.WriterConfig{Compression: parquet.Gzip}})
	data, err := gz.Marshal([]sparse{{ID: 1}})
	if _, codecs, _ := parquet.Layout(data); err != nil || codecs[0] != 2 {
		t.Fatalf("codec ids = %v, %v", codecs, err)
	}
}

// Errors about the file match codec.ErrMalformed; failures of the
// io.ReaderAt and a closed reader do not.
func TestErrorClasses(t *testing.T) {
	for _, m := range parquet.MalformedFiles() {
		if err := m.Read(m.Data); !errors.Is(err, codec.ErrMalformed) {
			t.Errorf("%s: %v does not match ErrMalformed", m.Name, err)
		}
	}
	good, _ := parquet.Codec.Marshal(sampleRows(3))
	failing := failingReader{bytes.NewReader(good), int64(len(good) - 8)}
	if _, err := parquet.NewReader[allTypes](failing, int64(len(good))); err == nil || errors.Is(err, codec.ErrMalformed) || !errors.Is(err, errDisk) {
		t.Fatalf("read failure = %v", err)
	}
	failing.at = 4 // the first column chunk
	r, err := parquet.NewReader[allTypes](failing, int64(len(good)))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := r.Read(make([]allTypes, 1)); errors.Is(err, codec.ErrMalformed) || !errors.Is(err, errDisk) {
		t.Fatalf("chunk read failure = %v", err)
	}
	if err := parquet.Codec.Unmarshal(good, new([]chan int)); !errors.Is(err, codec.ErrUnsupportedType) || errors.Is(err, codec.ErrMalformed) {
		t.Fatalf("unsupported row = %v", err)
	}
}

var errDisk = errors.New("disk failure")

// failingReader fails the reads that start at offset at.
type failingReader struct {
	r  io.ReaderAt
	at int64
}

func (f failingReader) ReadAt(p []byte, off int64) (int, error) {
	if off == f.at {
		return 0, errDisk
	}
	return f.r.ReadAt(p, off)
}

// Reading a closed reader returns an error, also in the middle of a row group.
func TestReadAfterClose(t *testing.T) {
	data, _ := parquet.Codec.Marshal(sampleRows(10))
	r, err := parquet.NewReader[allTypes](bytes.NewReader(data), int64(len(data)))
	if err != nil {
		t.Fatal(err)
	}
	if n, err := r.Read(make([]allTypes, 3)); n != 3 || err != nil {
		t.Fatalf("Read = %d, %v", n, err)
	}
	if err := r.Close(); err != nil {
		t.Fatal(err)
	}
	if n, err := r.Read(make([]allTypes, 3)); n != 0 || err == nil || errors.Is(err, codec.ErrMalformed) {
		t.Fatalf("Read after Close = %d, %v", n, err)
	}
}

// Nanosecond timestamps outside the int64 range, including the zero time,
// return an error instead of writing a different instant.
func TestNanosecondRange(t *testing.T) {
	type event struct {
		At    time.Time  `parquet:"at,timestamp(nanosecond)"`
		Opt   *time.Time `parquet:"opt,timestamp(nanosecond)"`
		Milli time.Time  `parquet:"milli,timestamp(millisecond)"`
	}
	ok := time.Date(2262, 4, 11, 0, 0, 0, 0, time.UTC)
	for _, bad := range []event{{}, {At: time.Date(2300, 1, 1, 0, 0, 0, 0, time.UTC)}, {At: ok, Opt: &time.Time{}}} {
		var buf bytes.Buffer
		w := newWriter[event](t, &buf, parquet.WriterConfig{})
		if n, err := w.Write([]event{{At: ok}, bad}); n != 0 || err == nil || !strings.Contains(err.Error(), "row 1") {
			t.Fatalf("Write(%v) = %d, %v", bad, n, err)
		}
	}
	in := []event{{At: ok, Opt: &ok, Milli: time.Time{}.UTC()}, {At: time.Unix(0, -1).UTC()}}
	data, err := parquet.Codec.Marshal(in)
	if err != nil {
		t.Fatal(err)
	}
	var out []event
	if err := parquet.Codec.Unmarshal(data, &out); err != nil || !out[0].At.Equal(ok) || !out[0].Opt.Equal(ok) || !out[0].Milli.Equal(time.Time{}) || !out[1].At.Equal(in[1].At) {
		t.Fatalf("round trip = %+v, %v", out, err)
	}
}

// toggleReader fails every read once fail is set.
type toggleReader struct {
	r    io.ReaderAt
	fail *bool
}

func (t toggleReader) ReadAt(p []byte, off int64) (int, error) {
	if *t.fail {
		return 0, errDisk
	}
	return t.r.ReadAt(p, off)
}

func TestReaderAll(t *testing.T) {
	var buf bytes.Buffer
	w := newWriter[allTypes](t, &buf, parquet.WriterConfig{RowGroupSize: 300})
	rows := sampleRows(700)
	if _, err := w.Write(rows); err != nil {
		t.Fatal(err)
	}
	if err := w.Close(); err != nil {
		t.Fatal(err)
	}
	data := buf.Bytes()
	open := func(r io.ReaderAt) *parquet.Reader[allTypes] {
		t.Helper()
		pr, err := parquet.NewReader[allTypes](r, int64(len(data)))
		if err != nil {
			t.Fatal(err)
		}
		return pr
	}

	r := open(bytes.NewReader(data))
	var got []allTypes
	for row, err := range r.All() {
		if err != nil {
			t.Fatal(err)
		}
		got = append(got, row)
	}
	if !reflect.DeepEqual(got, rows) {
		t.Fatalf("All read %d rows, want %d equal rows", len(got), len(rows))
	}
	if _, err := r.Read(make([]allTypes, 1)); err == nil {
		t.Fatal("reader still open after All")
	}

	// Breaking out of the loop closes the reader.
	r = open(bytes.NewReader(data))
	n := 0
	for _, err := range r.All() {
		if err != nil {
			t.Fatal(err)
		}
		if n++; n == 10 {
			break
		}
	}
	if _, err := r.Read(make([]allTypes, 1)); err == nil {
		t.Fatal("reader still open after break")
	}

	// An error ends the iteration after the rows read before it, here the
	// first row group, which the reader holds in memory.
	fail := false
	r = open(toggleReader{bytes.NewReader(data), &fail})
	n = 0
	var last error
	for row, err := range r.All() {
		if err != nil {
			if last != nil || !reflect.DeepEqual(row, allTypes{}) {
				t.Fatalf("error pair %+v, %v after %v", row, err, last)
			}
			last = err
			continue
		}
		n++
		fail = true
	}
	if n != 300 || !errors.Is(last, errDisk) || errors.Is(last, codec.ErrMalformed) {
		t.Fatalf("read %d rows, then %v", n, last)
	}
	// A closed reader yields a single error.
	pairs := 0
	for _, err := range r.All() {
		if pairs++; err == nil {
			t.Fatal("closed reader yielded a row")
		}
	}
	if pairs != 1 {
		t.Fatalf("closed reader yielded %d pairs", pairs)
	}
}
