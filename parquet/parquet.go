// Package parquet encodes slices of records as Parquet files and streams typed
// rows in bounded row groups. The package uses only the standard library.
//
// Rows are flat structs. Exported fields define columns, parquet tags set
// their names, and pointer fields are optional columns that hold nulls.
// Supported field types are bool, integers, floats, string, []byte, [N]byte
// and time.Time. A time.Time is a UTC timestamp in microseconds unless its
// tag adds timestamp(millisecond), timestamp(nanosecond) or date.
//
// Readers match columns by name and ignore the rest, so they can read files
// from other tools. They accept data pages of both versions, dictionary,
// RLE, delta and byte-stream-split encodings, legacy INT96 timestamps, and
// Snappy, Gzip or uncompressed pages. Nested and repeated columns, and other
// compression codecs, return an error when a row type asks for them.
// Malformed files return an error matching [codec.ErrMalformed].
package parquet

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"reflect"

	"github.com/luminyra/codec"
	"github.com/luminyra/codec/internal/format"
)

// Codec reads and writes complete Parquet files. Marshal accepts a slice of
// records, and Unmarshal fills a pointer to a slice, matching columns by name.
var Codec codec.Codec = fileCodec{}

type fileCodec struct{}

func (fileCodec) ContentType() string { return "application/vnd.apache.parquet" }

func (fileCodec) Marshal(v any) ([]byte, error) {
	rows := reflect.ValueOf(v)
	if rows.Kind() != reflect.Slice {
		return nil, fmt.Errorf("parquet: expected a slice, got %T: %w", v, codec.ErrUnsupportedType)
	}
	var out bytes.Buffer
	w, err := newRowWriter(&out, rows.Type().Elem(), WriterConfig{})
	if err != nil {
		return nil, err
	}
	if _, err := w.writeRows(rows); err != nil {
		return nil, err
	}
	if err := w.close(); err != nil {
		return nil, err
	}
	return out.Bytes(), nil
}

func (c fileCodec) Unmarshal(data []byte, v any) error {
	return classify(c.unmarshal(data, v))
}

func (fileCodec) unmarshal(data []byte, v any) error {
	dest := reflect.ValueOf(v)
	if dest.Kind() != reflect.Pointer || dest.IsNil() || dest.Elem().Kind() != reflect.Slice {
		return fmt.Errorf("parquet: expected a pointer to a slice, got %T: %w", v, codec.ErrUnsupportedType)
	}
	sliceType := dest.Elem().Type()
	r, err := newRowReader(bytes.NewReader(data), int64(len(data)), sliceType.Elem())
	if err != nil {
		return err
	}
	rows := reflect.MakeSlice(sliceType, 0, 0)
	batch := reflect.MakeSlice(sliceType, 1024, 1024)
	for {
		n, err := r.read(batch)
		rows = reflect.AppendSlice(rows, batch.Slice(0, n))
		if err == io.EOF {
			dest.Elem().Set(rows)
			return nil
		}
		if err != nil {
			return err
		}
	}
}

// Compression is the compression codec used for column pages.
type Compression int

const (
	// Snappy is the default and the most widely supported codec.
	Snappy Compression = iota
	// Uncompressed stores pages as they are.
	Uncompressed
	// Gzip compresses better and more slowly than Snappy.
	Gzip
)

// WriterConfig controls the layout of Parquet files.
type WriterConfig struct {
	// Compression defaults to Snappy.
	Compression Compression
	// RowGroupSize sets the maximum rows per group. Zero uses 128 Ki rows.
	// A writer buffers one row group of encoded values in memory.
	RowGroupSize int
}

// Writer writes successive batches of rows to a single Parquet file.
type Writer[T any] struct {
	rows *rowWriter
	err  error
}

// NewWriter creates a writer for records of type T. Write or Close reports
// invalid schemas and configuration. Close completes the file footer.
func NewWriter[T any](w io.Writer, cfg WriterConfig) *Writer[T] {
	rows, err := newRowWriter(w, reflect.TypeFor[T](), cfg)
	return &Writer[T]{rows, err}
}

// Write appends rows in order and returns the count accepted before any error.
func (w *Writer[T]) Write(rows []T) (int, error) {
	if w.err != nil {
		return 0, w.err
	}
	return w.rows.writeRows(reflect.ValueOf(rows))
}

// Close flushes the last row group and writes the footer to the supplied writer.
func (w *Writer[T]) Close() error {
	if w.err != nil {
		return w.err
	}
	return w.rows.close()
}

// classify marks errors about the file as malformed input. Failures of the
// io.ReaderAt and io.EOF keep their meaning.
func classify(err error) error {
	if _, ok := errors.AsType[*readError](err); ok || err == io.EOF {
		return err
	}
	return format.Malformed(err)
}

// Reader reads successive batches of rows from a Parquet file.
type Reader[T any] struct{ rows *rowReader }

// NewReader opens a file of size bytes and projects its columns onto the
// exported fields of T by name. Additional file columns are ignored. A field
// whose column is absent must be a pointer, which reads as nil.
func NewReader[T any](r io.ReaderAt, size int64) (*Reader[T], error) {
	rows, err := newRowReader(r, size, reflect.TypeFor[T]())
	if err != nil {
		return nil, classify(err)
	}
	return &Reader[T]{rows}, nil
}

// Read fills rows and returns the count read. It may return rows and io.EOF together.
// It holds one row group of the selected columns in memory.
func (r *Reader[T]) Read(rows []T) (int, error) {
	n, err := r.rows.read(reflect.ValueOf(rows))
	return n, classify(err)
}

// Close releases the reader's resources. The caller owns the underlying file.
func (r *Reader[T]) Close() error {
	r.rows.chunks, r.rows.groups = nil, nil
	return nil
}
