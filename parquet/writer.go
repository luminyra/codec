package parquet

import (
	"bytes"
	"compress/gzip"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"math"
	"reflect"
	"time"

	"github.com/luminyra/codec"
)

var magic = []byte("PAR1")

// columnBuffer accumulates one column of the current row group.
type columnBuffer struct {
	data   []byte  // PLAIN values of non-null entries
	levels []uint8 // definition levels, for optional columns
	bools  int     // booleans packed so far
}

// rowWriter writes rows of a reflected type. Writer[T] and Codec share it.
type rowWriter struct {
	out       io.Writer
	cfg       WriterConfig
	rowType   reflect.Type
	cols      []column
	bufs      []columnBuffer
	rows      int // rows in the current group
	offset    int64
	groups    [][]byte // encoded RowGroup structs
	totalRows int64
	err       error
}

func newRowWriter(out io.Writer, rowType reflect.Type, cfg WriterConfig) (*rowWriter, error) {
	if out == nil || cfg.RowGroupSize < 0 || cfg.Compression < Snappy || cfg.Compression > Gzip {
		return nil, errors.New("parquet: writer must be non-nil, row group size non-negative and compression known")
	}
	cols, err := columnsOf(rowType)
	if err != nil {
		return nil, err
	}
	if cfg.RowGroupSize == 0 {
		cfg.RowGroupSize = 128 * 1024
	}
	return &rowWriter{out: out, cfg: cfg, rowType: rowType, cols: cols, bufs: make([]columnBuffer, len(cols))}, nil
}

func (w *rowWriter) write(p []byte) {
	if w.err != nil {
		return
	}
	if w.offset == 0 {
		if _, w.err = w.out.Write(magic); w.err != nil {
			return
		}
		w.offset = int64(len(magic))
	}
	n, err := w.out.Write(p)
	w.offset += int64(n)
	w.err = err
}

// writeRows validates every row before appending any, so a nil row or a
// value the file cannot represent leaves the file unchanged.
func (w *rowWriter) writeRows(rows reflect.Value) (int, error) {
	if w.err != nil {
		return 0, w.err
	}
	for i := range rows.Len() {
		if err := w.validate(i, rows.Index(i)); err != nil {
			return 0, err
		}
	}
	for i := range rows.Len() {
		row := reflect.Indirect(rows.Index(i))
		for c := range w.cols {
			w.appendValue(c, row.FieldByIndex(w.cols[c].index))
		}
		if w.rows++; w.rows == w.cfg.RowGroupSize {
			w.flush()
		}
		if w.err != nil {
			return i, w.err
		}
	}
	return rows.Len(), nil
}

// validate checks row i: a pointer row must be non-nil, and a nanosecond
// timestamp must lie within the int64 range of Unix nanoseconds, from 1677
// to 2262, which excludes the zero time.Time.
func (w *rowWriter) validate(i int, row reflect.Value) error {
	if row.Kind() == reflect.Pointer {
		if row.IsNil() {
			return fmt.Errorf("parquet: row %d is nil: %w", i, codec.ErrUnsupportedType)
		}
		row = row.Elem()
	}
	for _, c := range w.cols {
		if c.unit != unitNanos {
			continue
		}
		v := row.FieldByIndex(c.index)
		if c.optional {
			if v.IsNil() {
				continue
			}
			v = v.Elem()
		}
		if t := v.Interface().(time.Time); !time.Unix(0, t.UnixNano()).Equal(t) {
			return fmt.Errorf("parquet: row %d column %s: %v is outside the range of nanosecond timestamps, 1677 to 2262", i, c.name, t)
		}
	}
	return nil
}

func (w *rowWriter) appendValue(i int, v reflect.Value) {
	c, b := &w.cols[i], &w.bufs[i]
	if c.optional {
		if v.IsNil() {
			b.levels = append(b.levels, 0)
			return
		}
		b.levels = append(b.levels, 1)
		v = v.Elem()
	}
	switch c.phys {
	case typeBoolean:
		if b.bools%8 == 0 {
			b.data = append(b.data, 0)
		}
		if v.Bool() {
			b.data[len(b.data)-1] |= 1 << (b.bools % 8)
		}
		b.bools++
	case typeInt32:
		var n int64
		switch {
		case c.date:
			y, m, d := v.Interface().(time.Time).Date()
			n = time.Date(y, m, d, 0, 0, 0, 0, time.UTC).Unix() / 86400
		case c.unsigned:
			n = int64(v.Uint())
		default:
			n = v.Int()
		}
		b.data = binary.LittleEndian.AppendUint32(b.data, uint32(n))
	case typeInt64:
		var n int64
		switch {
		case c.unit != unitNone:
			switch t := v.Interface().(time.Time); c.unit {
			case unitMillis:
				n = t.UnixMilli()
			case unitMicros:
				n = t.UnixMicro()
			default:
				n = t.UnixNano()
			}
		case c.unsigned:
			n = int64(v.Uint())
		default:
			n = v.Int()
		}
		b.data = binary.LittleEndian.AppendUint64(b.data, uint64(n))
	case typeFloat:
		b.data = binary.LittleEndian.AppendUint32(b.data, math.Float32bits(float32(v.Float())))
	case typeDouble:
		b.data = binary.LittleEndian.AppendUint64(b.data, math.Float64bits(v.Float()))
	case typeByteArray:
		var p []byte
		if v.Kind() == reflect.String {
			p = []byte(v.String())
		} else {
			p = v.Bytes()
		}
		b.data = binary.LittleEndian.AppendUint32(b.data, uint32(len(p)))
		b.data = append(b.data, p...)
	case typeFixed:
		start := len(b.data)
		b.data = append(b.data, make([]byte, c.length)...)
		reflect.Copy(reflect.ValueOf(b.data[start:]), v)
	}
}

// flush writes the buffered rows as one row group with a data page per column.
func (w *rowWriter) flush() {
	if w.rows == 0 || w.err != nil {
		return
	}
	var group thriftWriter
	group.begin()
	group.list(1, tStruct, len(w.cols))
	var groupBytes int64
	for i := range w.cols {
		chunk, size := w.writeChunk(i)
		group.buf = append(group.buf, chunk...)
		groupBytes += size
	}
	group.i64(2, groupBytes)
	group.i64(3, int64(w.rows))
	group.end()
	w.groups = append(w.groups, group.buf)
	w.totalRows += int64(w.rows)
	w.rows = 0
}

// writeChunk writes column i's page and returns its ColumnChunk struct and
// uncompressed size.
func (w *rowWriter) writeChunk(i int) ([]byte, int64) {
	c, b := &w.cols[i], &w.bufs[i]
	var body []byte
	if c.optional {
		levels := encodeRuns(nil, b.levels, 1)
		body = binary.LittleEndian.AppendUint32(body, uint32(len(levels)))
		body = append(body, levels...)
	}
	body = append(body, b.data...)
	compressed, err := w.cfg.Compression.compress(body)
	// Readers reject pages above maxPage, so a larger one could not be read back.
	if err == nil && (len(body) > maxPage || len(compressed) > maxPage) {
		err = fmt.Errorf("parquet: column %s page exceeds 1 GiB; use a smaller row group", c.name)
	}
	if err != nil {
		w.err = err
		return nil, 0
	}
	var header thriftWriter
	header.begin()
	header.i32(1, 0) // DATA_PAGE
	header.i32(2, int32(len(body)))
	header.i32(3, int32(len(compressed)))
	header.structField(5)
	header.i32(1, int32(w.rows))
	header.i32(2, encPlain)
	header.i32(3, encRLE)
	header.i32(4, encRLE)
	header.end()
	header.end()

	pageOffset := max(w.offset, int64(len(magic)))
	w.write(header.buf)
	w.write(compressed)
	uncompressed := int64(len(header.buf) + len(body))
	total := int64(len(header.buf) + len(compressed))
	*b = columnBuffer{data: b.data[:0], levels: b.levels[:0]}

	var chunk thriftWriter
	chunk.begin()
	chunk.i64(2, pageOffset)
	chunk.structField(3)
	chunk.i32(1, int32(c.phys))
	chunk.list(2, tI32, 2)
	chunk.varint(zigzag(encPlain))
	chunk.varint(zigzag(encRLE))
	chunk.list(3, tBinary, 1)
	chunk.varint(uint64(len(c.name)))
	chunk.buf = append(chunk.buf, c.name...)
	chunk.i32(4, int32(w.cfg.Compression.id()))
	chunk.i64(5, int64(w.rows))
	chunk.i64(6, uncompressed)
	chunk.i64(7, total)
	chunk.i64(9, pageOffset)
	chunk.end()
	chunk.end()
	return chunk.buf, uncompressed
}

// close flushes the last group and writes the footer.
func (w *rowWriter) close() error {
	w.flush()
	var meta thriftWriter
	meta.begin()
	meta.i32(1, 1)
	meta.list(2, tStruct, len(w.cols)+1)
	meta.begin()
	meta.binary(4, []byte("schema"))
	meta.i32(5, int32(len(w.cols)))
	meta.end()
	for i := range w.cols {
		w.cols[i].writeElement(&meta)
	}
	meta.i64(3, w.totalRows)
	meta.list(4, tStruct, len(w.groups))
	for _, g := range w.groups {
		meta.buf = append(meta.buf, g...)
	}
	meta.binary(6, []byte("luminyra codec/parquet"))
	meta.end()
	w.write(meta.buf)
	w.write(binary.LittleEndian.AppendUint32(nil, uint32(len(meta.buf))))
	w.write(magic)
	if w.err == nil {
		w.err = errors.New("parquet: writer is closed")
		return nil
	}
	return w.err
}

func (c Compression) id() int {
	return map[Compression]int{Uncompressed: 0, Snappy: 1, Gzip: 2}[c]
}

func (c Compression) compress(p []byte) ([]byte, error) {
	switch c {
	case Snappy:
		return snappyEncode(p), nil
	case Gzip:
		var out bytes.Buffer
		z := gzip.NewWriter(&out)
		z.Write(p)
		err := z.Close()
		return out.Bytes(), err
	}
	return p, nil
}
