package parquet

import (
	"bytes"
	"compress/gzip"
	"encoding/binary"
	"math"
)

// Layout returns the rows of each row group and the compression codec ID of
// each column chunk, for tests that inspect files.
func Layout(data []byte) (rows []int64, codecs []int32, err error) {
	meta, err := readFooter(bytes.NewReader(data), int64(len(data)))
	if err != nil {
		return nil, nil, err
	}
	for _, g := range meta.list(4) {
		group := g.(tstruct)
		rows = append(rows, group.i64(3))
		for _, c := range group.list(1) {
			codecs = append(codecs, c.(tstruct).sub(3).i32(4))
		}
	}
	return rows, codecs, nil
}

// MalformedFile is a small file whose metadata or pages are hostile. Read
// decodes it into the row type that reaches the defect, and Want is part of
// the error it must return.
type MalformedFile struct {
	Name string
	Data []byte
	Want string
	Read func([]byte) error
}

type malformedColumn struct {
	name     string
	phys     int64
	optional bool
}

// testCodec bounds Unmarshal to 64 MiB, so a fuzzed file that declares many
// rows in a few bytes stays fast to reject.
var testCodec, _ = NewCodec(CodecConfig{MaxBytes: 64 << 20})

func readAs[T any](data []byte) error {
	var rows []T
	return testCodec.Unmarshal(data, &rows)
}

// streamAs reads up to 16 batches of 1024 rows with a Reader, so a file may
// declare more rows than Unmarshal accepts.
func streamAs[T any](data []byte) error {
	r, err := NewReader[T](bytes.NewReader(data), int64(len(data)))
	if err != nil {
		return err
	}
	batch := make([]T, 1024)
	for range 16 {
		if _, err := r.Read(batch); err != nil {
			return err
		}
	}
	return nil
}

// dictionaryPage is a PLAIN dictionary page holding the INT64 values.
func dictionaryPage(vals ...int64) []byte {
	var body []byte
	for _, v := range vals {
		body = binary.LittleEndian.AppendUint64(body, uint64(v))
	}
	return dictionaryOf(int32(len(vals)), body)
}

// dictionaryOf is a PLAIN dictionary page that declares n entries.
func dictionaryOf(n int32, body []byte) []byte {
	var h thriftWriter
	h.begin()
	h.i32(1, 2)
	h.i32(2, int32(len(body)))
	h.i32(3, int32(len(body)))
	h.structField(7)
	h.i32(1, n)
	h.i32(2, encPlain)
	h.end()
	h.end()
	return append(h.buf, body...)
}

// RepeatedFile returns a file of rows rows whose single INT64 column A holds
// 7 in every row, in a few dozen bytes however many rows it declares, or one
// byte per 2,048 rows for delta. The
// kind selects how the value repeats: "dictionary" is one dictionary entry
// and a single RLE run of indexes, "delta" zero-width DELTA_BINARY_PACKED
// miniblocks, and "null" an optional column whose definition levels are one
// run of nulls.
func RepeatedFile(kind string, rows int32) []byte {
	col := []malformedColumn{{"A", typeInt64, kind == "null"}}
	var chunk []byte
	switch kind {
	case "dictionary":
		body := binary.AppendUvarint([]byte{0}, uint64(rows)<<1) // width 0, one run
		chunk = append(dictionaryPage(7), malformedChunk(rows, encRLEDictionary, append(body, 0))...)
	case "delta":
		body := binary.AppendUvarint(nil, maxDeltaBlock)
		body = binary.AppendUvarint(body, 1)
		body = binary.AppendUvarint(body, uint64(rows))
		body = binary.AppendUvarint(body, zigzag(7))
		for range (int(rows) + maxDeltaBlock - 2) / maxDeltaBlock {
			body = append(body, 0, 0) // min delta 0, width 0
		}
		chunk = malformedChunk(rows, encDeltaBinary, body)
	case "null":
		levels := binary.AppendUvarint(nil, uint64(rows)<<1)
		levels = append(levels, 0)
		chunk = malformedChunk(rows, encPlain, append(binary.LittleEndian.AppendUint32(nil, uint32(len(levels))), levels...))
	}
	return malformedLayout(col, int64(rows), chunk, 0, int64(len(chunk)))
}

// malformedLayout writes a file with one row group in which every column
// chunk starts after the magic, holds the bytes of chunk and claims claimed
// bytes.
func malformedLayout(cols []malformedColumn, rows int64, chunk []byte, compression, claimed int64) []byte {
	return malformedGroups(1, cols, rows, chunk, compression, claimed)
}

// malformedGroups is malformedLayout with a number of row groups, which all
// have the same column chunk.
func malformedGroups(groups int, cols []malformedColumn, rows int64, chunk []byte, compression, claimed int64) []byte {
	out := append(bytes.Clone(magic), chunk...)
	var m thriftWriter
	m.begin()
	m.i32(1, 1)
	m.list(2, tStruct, len(cols)+1)
	m.begin()
	m.binary(4, []byte("schema"))
	m.i32(5, int32(len(cols)))
	m.end()
	for _, c := range cols {
		m.begin()
		m.i32(1, int32(c.phys))
		if c.optional {
			m.i32(3, 1)
		} else {
			m.i32(3, 0)
		}
		m.binary(4, []byte(c.name))
		m.end()
	}
	m.i64(3, rows)
	m.list(4, tStruct, groups)
	for range groups {
		m.begin()
		m.list(1, tStruct, len(cols))
		for _, c := range cols {
			m.begin()
			m.i64(2, int64(len(magic)))
			m.structField(3)
			m.i32(1, int32(c.phys))
			m.i32(4, int32(compression))
			m.i64(5, rows)
			m.i64(7, claimed)
			m.i64(9, int64(len(magic)))
			m.end()
			m.end()
		}
		m.i64(3, rows)
		m.end()
	}
	m.end()
	out = append(out, m.buf...)
	out = binary.LittleEndian.AppendUint32(out, uint32(len(m.buf)))
	return append(out, magic...)
}

// malformedChunk is one data page of n values in the given encoding.
func malformedChunk(n, encoding int32, body []byte) []byte {
	var h thriftWriter
	h.begin()
	h.i32(1, 0)
	h.i32(2, int32(len(body)))
	h.i32(3, int32(len(body)))
	h.structField(5)
	h.i32(1, n)
	h.i32(2, encoding)
	h.end()
	h.end()
	return append(h.buf, body...)
}

// malformedV2 is a version 2 data page of one value whose level lengths sum
// to more than its uncompressed size.
func malformedV2(compressed []byte) []byte {
	page := append([]byte{1, 2, 3, 4, 5}, compressed...)
	var h thriftWriter
	h.begin()
	h.i32(1, 3)
	h.i32(2, 0)
	h.i32(3, int32(len(page)))
	h.structField(8)
	h.i32(1, 1)
	h.i32(4, 0)
	h.i32(5, 5)
	h.i32(6, 0)
	h.end()
	h.end()
	return append(h.buf, page...)
}

// MalformedFiles returns the hostile files of the reader's regression tests,
// which also seed FuzzReader.
func MalformedFiles() []MalformedFile {
	int64Col := []malformedColumn{{"A", typeInt64, false}}
	type int64Row struct{ A int64 }
	type stringRow struct{ A string }
	type optionalRow struct{ A *int64 }
	type missingRow struct {
		B *int64
		A int64
	}
	deltaBody := []byte{0x80, 0x01, 0x04, 0x01, 0x00} // block 128, 4 miniblocks, 1 value
	huge := binary.AppendUvarint(nil, 1<<63)          // block size
	huge = append(huge, 0x01, 0x02, 0x00, 0x00, 0x00) // 1 miniblock, 2 values, first 0, min delta 0, width 0
	snappyClaim := func() []byte {
		var h thriftWriter
		h.begin()
		h.i32(1, 0)
		h.i32(2, 1<<30)
		body := binary.AppendUvarint(nil, 1<<30)
		h.i32(3, int32(len(body)))
		h.structField(5)
		h.i32(1, 1)
		h.i32(2, 0)
		h.end()
		h.end()
		return append(h.buf, body...)
	}()
	// A dictionary of 128 Ki zeros takes 1 MiB and compresses to a few bytes.
	sharedChunk := func() []byte {
		zeros := make([]byte, 1<<20)
		body := snappyEncode(zeros)
		var h thriftWriter
		h.begin()
		h.i32(1, 2)
		h.i32(2, int32(len(zeros)))
		h.i32(3, int32(len(body)))
		h.structField(7)
		h.i32(1, int32(len(zeros)/8))
		h.i32(2, encPlain)
		h.end()
		h.end()
		index := snappyEncode([]byte{0, 2, 0}) // width 0, one run of one entry
		dict := append(h.buf, body...)
		h = thriftWriter{}
		h.begin()
		h.i32(1, 0)
		h.i32(2, 3)
		h.i32(3, int32(len(index)))
		h.structField(5)
		h.i32(1, 1)
		h.i32(2, encRLEDictionary)
		h.end()
		h.end()
		return append(append(dict, h.buf...), index...)
	}()
	var gz bytes.Buffer
	zw := gzip.NewWriter(&gz)
	_, _ = zw.Write(make([]byte, 8))
	_ = zw.Close()
	file := func(cols []malformedColumn, rows int64, chunk []byte, compression int64) []byte {
		return malformedLayout(cols, rows, chunk, compression, int64(len(chunk)))
	}
	return []MalformedFile{
		{"chunk larger than the file", malformedLayout(int64Col, 1, nil, 0, 1<<32), "column chunk exceeds the file", readAs[int64Row]},
		{"chunk past the end", malformedLayout(int64Col, 1, nil, 0, 1<<20), "column chunk exceeds the file", readAs[int64Row]},
		{"row groups that share a chunk", malformedGroups(1000, int64Col, 1, sharedChunk, 1, int64(len(sharedChunk))), "column chunks overlap", readAs[int64Row]},
		{"rows without a missing column", file(int64Col, math.MaxInt32, nil, 0), "invalid metadata", streamAs[missingRow]},
		{"rows of an optional column", file([]malformedColumn{{"A", typeInt64, true}}, math.MaxInt32, nil, 0), "invalid metadata", streamAs[optionalRow]},
		{"rows of missing columns only", file(int64Col, math.MaxInt32, nil, 0), "limit", readAs[struct{ B *int64 }]},
		{"dictionary run of 2^31 rows", RepeatedFile("dictionary", math.MaxInt32), "limit", readAs[int64Row]},
		{"zero-length dictionary of 2^31 entries", file([]malformedColumn{{"A", typeFixed, false}}, 1, dictionaryOf(math.MaxInt32, nil), 0), "zero-length values", readAs[struct{ A [0]byte }]},
		{"duplicate column names", file([]malformedColumn{{"A", typeInt64, false}, {"A", typeInt64, false}}, 1, nil, 0), `more than one column named "A"`, readAs[int64Row]},
		{"snappy page claims 1 GiB", file(int64Col, 1, snappyClaim, 1), "corrupt Snappy data", readAs[int64Row]},
		{"delta binary in a string column", file([]malformedColumn{{"A", typeByteArray, false}}, 1, malformedChunk(1, encDeltaBinary, deltaBody), 0), "encoding 5 cannot hold physical type 6", readAs[stringRow]},
		{"delta binary in an optional string column", file([]malformedColumn{{"A", typeByteArray, true}}, 1, malformedChunk(1, encDeltaBinary, append([]byte{2, 0, 0, 0, 2, 1}, deltaBody...)), 0), "encoding 5 cannot hold physical type 6", readAs[struct{ A *string }]},
		{"delta length in an int64 column", file(int64Col, 1, malformedChunk(1, encDeltaLength, deltaBody), 0), "encoding 6 cannot hold physical type 2", readAs[int64Row]},
		{"delta byte array in an int64 column", file(int64Col, 1, malformedChunk(1, encDeltaByteArray, deltaBody), 0), "encoding 7 cannot hold physical type 2", readAs[int64Row]},
		{"delta block of 2^63 values", file(int64Col, 2, malformedChunk(2, encDeltaBinary, huge), 0), "corrupt page data", readAs[int64Row]},
		{"gzip page with negative size", file(int64Col, 1, malformedV2(gz.Bytes()), 2), "corrupt page data", readAs[int64Row]},
		{"snappy page with negative size", file(int64Col, 1, malformedV2(binary.AppendUvarint(nil, 1<<64-5)), 1), "corrupt page data", readAs[int64Row]},
	}
}
