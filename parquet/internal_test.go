package parquet

import (
	"bytes"
	"encoding/binary"
	"math"
	"math/rand/v2"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"
)

func TestSnappyVectors(t *testing.T) {
	for _, tc := range []struct {
		name string
		wire []byte
		want string
	}{
		{"literal", []byte{3, 0x08, 'a', 'b', 'c'}, "abc"},
		{"copy1 overlapping", []byte{10, 0x00, 'a', 0x15, 0x01}, "aaaaaaaaaa"},
		{"copy2", []byte{6, 0x08, 'x', 'y', 'z', 0x0a, 0x03, 0x00}, "xyzxyz"},
		{"copy4", []byte{6, 0x08, 'x', 'y', 'z', 0x0b, 0x03, 0, 0, 0}, "xyzxyz"},
		{"literal 60", append([]byte{61, 60 << 2, 60}, bytes.Repeat([]byte{'q'}, 61)...), string(bytes.Repeat([]byte{'q'}, 61))},
		{"literal 62", append([]byte{2, 62 << 2, 1, 0, 0}, 'h', 'i'), "hi"},
		{"literal 63", append([]byte{2, 63 << 2, 1, 0, 0, 0}, 'h', 'i'), "hi"},
		{"empty", []byte{0}, ""},
	} {
		got, err := snappyDecode(tc.wire, len(tc.want))
		if err != nil || string(got) != tc.want {
			t.Errorf("%s: %q, %v", tc.name, got, err)
		}
	}
	for _, bad := range [][]byte{
		{}, {5, 0x08, 'a'}, {3, 0x08, 'a', 'b', 'c', 'd'}, {4, 0x00, 'a', 0x15, 0x02},
		{4, 0x01}, {4, 0x02, 0}, {4, 0x03, 0, 0}, {4, 0x00, 'a', 0x0a, 0, 0},
		{4, 0x00, 'a', 0x0b, 0, 0, 0, 0}, {4, 61 << 2, 0}, {9, 0x00, 'a', 0x15, 0x01},
		{4, 0x10, 'a', 'b', 'c', 'd', 'e'},
	} {
		if _, err := snappyDecode(bad, 4); err == nil {
			t.Errorf("accepted %x", bad)
		}
	}
}

func TestSnappyRoundTrip(t *testing.T) {
	r := rand.New(rand.NewPCG(1, 2))
	random := make([]byte, 200_000)
	for i := range random {
		random[i] = byte(r.Uint32())
	}
	repetitive := bytes.Repeat([]byte("order-1234,paid;"), 20_000)
	for _, in := range [][]byte{nil, {1}, []byte("abcd"), random[:70], random[:300], random, repetitive, append(slices.Clone(random[:1000]), repetitive...)} {
		enc := snappyEncode(in)
		out, err := snappyDecode(enc, len(in))
		if err != nil || !bytes.Equal(out, in) {
			t.Fatalf("round trip of %d bytes failed: %v", len(in), err)
		}
	}
	if enc := snappyEncode(repetitive); len(enc) > len(repetitive)/10 {
		t.Errorf("repetitive input compressed to %d of %d bytes", len(enc), len(repetitive))
	}
}

func FuzzSnappy(f *testing.F) {
	f.Add([]byte("abcabcabcabc"), []byte{12, 0x08, 'a', 'b', 'c', 0x25, 0x03})
	f.Fuzz(func(t *testing.T, plain, compressed []byte) {
		out, err := snappyDecode(snappyEncode(plain), len(plain))
		if err != nil || !bytes.Equal(out, plain) {
			t.Fatalf("round trip failed: %v", err)
		}
		if n, k := binary.Uvarint(compressed); k > 0 && n < 1<<20 {
			_, _ = snappyDecode(compressed, int(n))
		}
	})
}

func TestHybridAndDeltaVectors(t *testing.T) {
	// Bit-packed run from the Parquet encodings specification.
	got, err := decodeHybrid([]byte{0x03, 0x88, 0xc6, 0xfa}, 3, 8)
	if err != nil || !slices.Equal(got, []int{0, 1, 2, 3, 4, 5, 6, 7}) {
		t.Fatalf("bit-packed = %v, %v", got, err)
	}
	// An RLE run of a two-byte value, truncated to the requested count.
	if got, err := decodeHybrid([]byte{0x0a, 0x34, 0x12}, 9, 3); err != nil || !slices.Equal(got, []int{0x1234, 0x1234, 0x1234}) {
		t.Fatalf("rle = %v, %v", got, err)
	}
	for _, bad := range [][]byte{{}, {0x80}, {0x02}, {0x00, 1}, {0x03}, {0x05, 0}} {
		if _, err := decodeHybrid(bad, 8, 4); err == nil {
			t.Errorf("hybrid accepted %x", bad)
		}
	}
	if _, err := decodeHybrid([]byte{2, 1}, 33, 1); err == nil {
		t.Error("accepted width 33")
	}
	if enc := encodeRuns(nil, []uint8{1, 1, 1, 0, 1}, 1); !bytes.Equal(enc, []byte{6, 1, 2, 0, 2, 1}) {
		t.Errorf("runs = %x", enc)
	}

	// The two DELTA_BINARY_PACKED examples of the specification.
	one := []byte{0x80, 0x01, 0x04, 0x05, 0x02, 0x02, 0, 0, 0, 0}
	if v, n, err := decodeDeltaBinary(one, 10); err != nil || n != len(one) || !slices.Equal(v, []int64{1, 2, 3, 4, 5}) {
		t.Fatalf("example 1 = %v, %d, %v", v, n, err)
	}
	two := append([]byte{0x80, 0x01, 0x04, 0x08, 0x0e, 0x03, 2, 0, 0, 0, 0xc0, 0x3f}, make([]byte, 6)...)
	if v, _, err := decodeDeltaBinary(two, 10); err != nil || !slices.Equal(v, []int64{7, 5, 3, 1, 2, 3, 4, 5}) {
		t.Fatalf("example 2 = %v, %v", v, err)
	}
	if v, _, err := decodeDeltaBinary([]byte{0x80, 0x01, 0x04, 0x00, 0x00}, 10); err != nil || len(v) != 0 {
		t.Fatalf("empty = %v, %v", v, err)
	}
	for _, bad := range [][]byte{
		{}, {0x80, 0x01}, {0x80, 0x01, 0x04}, {0x80, 0x01, 0x04, 0x05}, {0x81, 0x01, 0x04, 0x05, 0x02},
		{0x80, 0x01, 0x04, 0x05, 0x02, 0x02}, {0x80, 0x01, 0x04, 0x05, 0x02, 0x02, 0, 0}, one[:len(one)-3],
		{0x80, 0x01, 0x04, 0x05, 0x02, 0x02, 65, 0, 0, 0}, {0x80, 0x01, 0x04, 0x05, 0x02, 0x02, 8, 0, 0, 0},
		{0x80, 0x01, 0x04, 0x7f, 0x02},
	} {
		if _, _, err := decodeDeltaBinary(bad, 10); err == nil {
			t.Errorf("delta accepted %x", bad)
		}
	}
	// DELTA_LENGTH_BYTE_ARRAY of "ab", "c" and DELTA_BYTE_ARRAY of "ab", "ac".
	lengths := []byte{0x80, 0x01, 0x04, 0x02, 0x04, 0x01, 0, 0, 0, 0}
	if v, _, err := decodeDeltaLength(append(slices.Clone(lengths), "abc"...), 2); err != nil || string(v[0]) != "ab" || string(v[1]) != "c" {
		t.Fatalf("delta length = %q, %v", v, err)
	}
	prefixes := []byte{0x80, 0x01, 0x04, 0x02, 0x00, 0x02, 0, 0, 0, 0}
	suffixes := append([]byte{0x80, 0x01, 0x04, 0x02, 0x04, 0x01, 0, 0, 0, 0}, "abc"...)
	if v, err := decodeDeltaByteArray(append(slices.Clone(prefixes), suffixes...), 2); err != nil || string(v[0]) != "ab" || string(v[1]) != "ac" {
		t.Fatalf("delta byte array = %q, %v", v, err)
	}
	for _, bad := range [][]byte{lengths, append(slices.Clone(lengths), 'a'), {}} {
		if _, _, err := decodeDeltaLength(bad, 2); err == nil {
			t.Errorf("delta length accepted %x", bad)
		}
	}
	badPrefix := []byte{0x80, 0x01, 0x04, 0x02, 0x06, 0x02, 0, 0, 0, 0}
	for _, bad := range [][]byte{append(slices.Clone(badPrefix), suffixes...), prefixes, {}} {
		if _, err := decodeDeltaByteArray(bad, 2); err == nil {
			t.Errorf("delta byte array accepted %x", bad)
		}
	}
}

func TestPlainAndSplit(t *testing.T) {
	var v values
	if err := decodePlain(&v, []byte{0b101}, typeBoolean, 0, 3); err != nil || !slices.Equal(v.bools, []bool{true, false, true}) {
		t.Fatalf("bools = %v, %v", v.bools, err)
	}
	// An INT96 of noon on 1970-01-02: 12 hours of nanoseconds and Julian day 2440589.
	int96 := binary.LittleEndian.AppendUint64(nil, uint64(12*time.Hour))
	int96 = binary.LittleEndian.AppendUint32(int96, 2440589)
	v = values{}
	if err := decodePlain(&v, int96, typeInt96, 0, 1); err != nil || time.Unix(0, v.ints[0]).UTC() != time.Date(1970, 1, 2, 12, 0, 0, 0, time.UTC) {
		t.Fatalf("int96 = %v, %v", v.ints, err)
	}
	v = values{}
	if err := decodePlain(&v, nil, typeFixed, 0, 2); err != nil || len(v.bytes) != 2 {
		t.Fatalf("empty fixed = %v, %v", v.bytes, err)
	}
	for _, tc := range []struct {
		typ, length, n int
		data           []byte
	}{
		{typeBoolean, 0, 9, []byte{0}}, {typeInt32, 0, 2, make([]byte, 7)}, {typeInt64, 0, 1, make([]byte, 7)},
		{typeInt96, 0, 1, make([]byte, 11)}, {typeFloat, 0, 1, nil}, {typeDouble, 0, 1, make([]byte, 4)},
		{typeByteArray, 0, 1, []byte{1, 0, 0}}, {typeByteArray, 0, 1, []byte{5, 0, 0, 0, 'a'}},
		{typeFixed, 3, 2, make([]byte, 5)}, {typeFixed, -1, 1, nil}, {42, 0, 1, nil},
	} {
		if err := decodePlain(&values{}, tc.data, tc.typ, tc.length, tc.n); err == nil {
			t.Errorf("type %d accepted %x for %d values", tc.typ, tc.data, tc.n)
		}
	}
	// Byte stream split stores byte k of every value in stream k.
	f := math.Float32bits(1.5)
	split := []byte{byte(f), 0, byte(f >> 8), 0, byte(f >> 16), 0, byte(f >> 24), 0}
	v = values{}
	if err := decodeByteStreamSplit(&v, split, typeFloat, 0, 2); err != nil || !slices.Equal(v.floats, []float64{1.5, 0}) {
		t.Fatalf("split = %v, %v", v.floats, err)
	}
	if err := decodeByteStreamSplit(&v, split, typeByteArray, 0, 2); err == nil {
		t.Error("split accepted a byte array column")
	}
	// Dictionary lookups use the physical type of the dictionary.
	for _, dict := range []*values{{ints: []int64{7}}, {floats: []float64{7}}, {bytes: [][]byte{{7}}}, {bools: []bool{true}}} {
		var out values
		if out.appendIndex(dict, 0) != nil || out.len() != 1 || out.appendIndex(dict, 1) == nil || out.appendIndex(dict, -1) == nil {
			t.Errorf("dictionary %+v", dict)
		}
	}
}

func TestThriftReader(t *testing.T) {
	var w thriftWriter
	w.begin()
	w.i32(1, -5)
	w.i64(20, 1<<40) // a long delta uses the explicit field ID form
	w.bool(21, true)
	w.bool(22, false)
	w.binary(23, []byte("x"))
	w.list(24, tI32, 20)
	for i := range 20 {
		w.varint(zigzag(int64(i)))
	}
	w.field(25, tByte)
	w.buf = append(w.buf, 0xff)
	w.field(26, tI16)
	w.varint(zigzag(-3))
	w.field(27, tDouble)
	w.buf = binary.LittleEndian.AppendUint64(w.buf, math.Float64bits(2.5))
	w.field(28, tMap)
	w.varint(1)
	w.buf = append(w.buf, tI32<<4|tBinary, 2, 1, 'k')
	w.field(29, tMap)
	w.varint(0)
	w.list(30, tTrue, 2)
	w.buf = append(w.buf, tTrue, tFalse)
	w.field(31, tSet)
	w.buf = append(w.buf, 1<<4|tI32, 4)
	w.end()
	r := thriftReader{data: w.buf}
	s, err := r.readStruct()
	if err != nil {
		t.Fatal(err)
	}
	want := tstruct{1: int64(-5), 20: int64(1 << 40), 21: true, 22: false, 23: []byte("x"), 25: int64(-1), 26: int64(-3),
		27: 2.5, 28: nil, 29: nil, 30: []any{true, false}, 31: []any{int64(2)}}
	list := s[24].([]any)
	delete(s, 24)
	if !reflect.DeepEqual(s, want) || len(list) != 20 || list[19] != int64(19) {
		t.Fatalf("got %#v", s)
	}
	if s.boolean(21, false) != true || s.boolean(99, true) != true || s.str(23) != "x" {
		t.Fatal("accessors")
	}
	for _, bad := range [][]byte{
		{}, {0x15}, {0x18, 5, 'a'}, {0x19, 0xf5}, {0x19, 0x35, 2}, {0x1b, 5}, {0x1b, 1, 0x55}, {0x1b, 1, 0x55, 2},
		{0x17, 0, 0}, {0x1d}, {0x13}, {0x05, 0xff, 0xff, 0x7f}, {0x05}, {0x1c, 0x1c, 0x1c},
		{0x19, 0x31, 1, 2, 0},
	} {
		r := thriftReader{data: bad}
		if _, err := r.readStruct(); err == nil {
			t.Errorf("accepted %x", bad)
		}
	}
	// Structs, lists, sets and maps count toward one depth bound, so nested
	// containers cannot exhaust the stack outside readStruct either.
	for _, deep := range [][]byte{
		bytes.Repeat([]byte{0x1c}, maxThriftDepth+2),
		bytes.Repeat([]byte{0x19}, 3<<20),
		bytes.Repeat([]byte{0x1a}, maxThriftDepth+2),
		append([]byte{0x1b}, bytes.Repeat([]byte{1, 0xbb}, maxThriftDepth+2)...),
		append([]byte{0x19, 0x1c}, bytes.Repeat([]byte{0x19}, maxThriftDepth)...),
	} {
		r = thriftReader{data: deep}
		if _, err := r.readStruct(); err == nil || !strings.Contains(err.Error(), "nesting exceeds") {
			t.Errorf("deep nesting %x...: %v", deep[:4], err)
		}
		if r.depth != 0 {
			t.Errorf("depth %d after an error", r.depth)
		}
	}
	// Lists of structs just below the bound still decode.
	ok := append(bytes.Repeat([]byte{0x19, 0x1c}, maxThriftDepth/2-1), bytes.Repeat([]byte{0}, maxThriftDepth/2)...)
	r = thriftReader{data: ok}
	if _, err := r.readStruct(); err != nil {
		t.Errorf("%d levels: %v", maxThriftDepth, err)
	}
}

func TestDecompress(t *testing.T) {
	for _, codec := range []int{3, 4, 5, 6, 7, 99} {
		if _, err := decompress(codec, nil, 0); err == nil {
			t.Errorf("codec %d accepted", codec)
		}
	}
	if _, err := decompress(0, []byte{1}, 2); err == nil {
		t.Error("uncompressed size mismatch accepted")
	}
	gz, _ := Gzip.compress([]byte("hello"))
	for _, size := range []int{4, 6} {
		if _, err := decompress(2, gz, size); err == nil {
			t.Errorf("gzip size %d accepted", size)
		}
	}
	if _, err := decompress(2, []byte("not gzip"), 1); err == nil {
		t.Error("invalid gzip accepted")
	}
}
