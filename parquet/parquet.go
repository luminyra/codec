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
// Malformed files return an error matching [codec.ErrMalformed]. Column
// chunks must lie within the file, and a compressed page cannot claim more
// than its codec can produce from its bytes. Readers decompress one page of a
// column at a time and expand repeated values only as rows use them, so their
// memory follows the bytes of the file and the rows requested, whatever
// counts its headers declare.
package parquet

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"iter"
	"reflect"

	"github.com/luminyra/codec"
	"github.com/luminyra/codec/internal/format"
)

// Codec reads and writes complete Parquet files. Marshal accepts a slice of
// records or a pointer to one, and Unmarshal fills a pointer to a slice,
// matching columns by name. Unmarshal fills at most the default MaxBytes of
// [CodecConfig].
var Codec codec.Codec = fileCodec{}

// CodecConfig configures a codec created with [NewCodec].
type CodecConfig struct {
	// Writer controls the files that Marshal writes.
	Writer WriterConfig
	// MaxBytes bounds the memory that Unmarshal fills: the rows of the slice,
	// the values of pointer fields, and the bytes of string and []byte
	// fields. A small file can declare billions of rows, or repeat a long
	// value in every row, so Unmarshal rejects a file whose row groups
	// declare more rows than fit before decoding any, and stops with an error
	// once its values exceed the bound. Zero allows the larger of 1 GiB and
	// 64 times the size of the file. Use a [Reader] for files beyond it; its
	// memory follows the batch passed to Read.
	MaxBytes int64
}

// NewCodec returns a codec that writes files with cfg.Writer and bounds
// Unmarshal by cfg.MaxBytes. It returns an error for a negative MaxBytes or
// an invalid writer configuration.
func NewCodec(cfg CodecConfig) (codec.Codec, error) {
	if cfg.MaxBytes < 0 {
		return nil, errors.New("parquet: MaxBytes must be non-negative")
	}
	if _, err := newRowWriter(io.Discard, reflect.TypeFor[struct{ A int }](), cfg.Writer); err != nil {
		return nil, err
	}
	return fileCodec(cfg), nil
}

type fileCodec CodecConfig

func (fileCodec) ContentType() string { return "application/vnd.apache.parquet" }

func (c fileCodec) Marshal(v any) ([]byte, error) {
	rows := reflect.ValueOf(v)
	if rows.Kind() == reflect.Pointer && !rows.IsNil() && rows.Elem().Kind() == reflect.Slice {
		rows = rows.Elem()
	}
	if rows.Kind() != reflect.Slice {
		return nil, fmt.Errorf("parquet: expected a slice, got %T: %w", v, codec.ErrUnsupportedType)
	}
	var out bytes.Buffer
	w, err := newRowWriter(&out, rows.Type().Elem(), c.Writer)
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

func (c fileCodec) unmarshal(data []byte, v any) error {
	dest := reflect.ValueOf(v)
	if dest.Kind() != reflect.Pointer || dest.IsNil() || dest.Elem().Kind() != reflect.Slice {
		return fmt.Errorf("parquet: expected a pointer to a slice, got %T: %w", v, codec.ErrUnsupportedType)
	}
	sliceType := dest.Elem().Type()
	r, err := newRowReader(bytes.NewReader(data), int64(len(data)), sliceType.Elem())
	if err != nil {
		return err
	}
	r.limit = c.MaxBytes
	if r.limit == 0 {
		r.limit = max(1<<30, 64*int64(len(data)))
	}
	if r.declared() > r.limit/r.rowBytes() {
		return r.tooLarge()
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
}

// NewWriter creates a writer for records of type T. It returns an error when
// T is not a supported row type or cfg is invalid. Close completes the file
// footer.
func NewWriter[T any](w io.Writer, cfg WriterConfig) (*Writer[T], error) {
	rows, err := newRowWriter(w, reflect.TypeFor[T](), cfg)
	if err != nil {
		return nil, err
	}
	return &Writer[T]{rows}, nil
}

// Write appends rows in order and returns the count accepted before any error.
func (w *Writer[T]) Write(rows []T) (int, error) {
	return w.rows.writeRows(reflect.ValueOf(rows))
}

// Close flushes the last row group and writes the footer to the supplied writer.
func (w *Writer[T]) Close() error {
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
type Reader[T any] struct {
	rows   *rowReader
	closed bool
}

// NewReader opens a file of size bytes and projects its columns onto the
// exported fields of T by name. Additional file columns are ignored. A field
// whose column is absent must be a pointer, which reads as nil.
func NewReader[T any](r io.ReaderAt, size int64) (*Reader[T], error) {
	rows, err := newRowReader(r, size, reflect.TypeFor[T]())
	if err != nil {
		return nil, classify(err)
	}
	return &Reader[T]{rows: rows}, nil
}

// Read fills rows and returns the count read. It may return rows and io.EOF
// together. It holds the selected column chunks of one row group in memory,
// with one decompressed page of each.
func (r *Reader[T]) Read(rows []T) (int, error) {
	if r.closed {
		return 0, errors.New("parquet: reader is closed")
	}
	n, err := r.rows.read(reflect.ValueOf(rows))
	return n, classify(err)
}

// All returns an iterator over the remaining rows, read in batches. An error
// ends the iteration after a pair of the zero row and the error; io.EOF ends
// it without one. The iterator closes the reader when it ends, including when
// the loop body breaks early, so the reader serves a single iteration.
func (r *Reader[T]) All() iter.Seq2[T, error] {
	return func(yield func(T, error) bool) {
		defer r.Close()
		batch := make([]T, 256)
		for {
			n, err := r.Read(batch)
			for _, row := range batch[:n] {
				if !yield(row, nil) {
					return
				}
			}
			if err == io.EOF {
				return
			}
			if err != nil {
				var zero T
				yield(zero, err)
				return
			}
		}
	}
}

// Close releases the reader's resources; Read then returns an error. The
// caller owns the underlying file.
func (r *Reader[T]) Close() error {
	r.rows.chunks, r.rows.groups, r.closed = nil, nil, true
	return nil
}
