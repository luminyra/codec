// Package csv encodes slices of records as CSV documents and streams typed
// rows with configurable delimiters, UTF-8 BOM handling, formula injection
// protection, and bounded memory usage. The package uses only the standard
// library and the Luminyra codec packages.
//
// Rows are structs or pointers to structs. Exported fields define columns in
// declaration order, csv tags set their header names and options, "-" skips a
// field, and untagged embedded structs promote their fields unless they
// implement [encoding.TextMarshaler] or [encoding.TextUnmarshaler] (such as
// [time.Time]). Pointer fields represent optional values: nil writes an empty
// cell and an empty cell decodes as nil.
//
// Supported field types are bool, signed and unsigned integers, float32,
// float64, string, []byte (as UTF-8 text), [time.Time], [time.Duration], and
// types implementing [encoding.TextMarshaler] (for writing) or
// [encoding.TextUnmarshaler] (for reading). A [time.Time] uses RFC 3339 by
// default, or YYYY-MM-DD when its tag adds the "date" option. Adding
// "omitempty" writes zero values as empty cells and decodes empty cells as
// zero values.
//
// By default, writers neutralize spreadsheet formula injection by prefixing
// text cells beginning with '=', '+', '-', '@', '\t', or '\r' with a single
// quote (while preserving typed numeric fields, durations, and plain negative
// decimal numbers). Set [WriterConfig.Formulas] to [AllowFormulas] for
// lossless machine-to-machine round-trips, or [RejectFormulas] to refuse such
// cells.
//
// Readers automatically strip a leading UTF-8 BOM, validate UTF-8, reject
// duplicate header names, bound each record's size via [ReaderConfig.MaxRowBytes],
// and report row, line, and column context via [*RowError]. Decoding errors
// match [codec.ErrMalformed] (except failures of the underlying [io.Reader]),
// and unsupported Go types or targets match [codec.ErrUnsupportedType].
package csv

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"iter"
	"reflect"

	"github.com/luminyra/codec"
	"github.com/luminyra/codec/internal/format"
	"github.com/luminyra/codec/internal/limit"
)

// Codec reads and writes CSV documents with the "text/csv" media type using
// default [WriterConfig] and [ReaderConfig] settings. Marshal accepts a slice
// of structs or a pointer to one; Unmarshal fills a pointer to a slice,
// matching columns by header name. Unmarshal bounds cumulative allocations to
// the larger of 1 MiB and 64 times the input size.
var Codec codec.Codec = fileCodec{}

// Marshal encodes a slice of structs (or a pointer to one) as CSV using
// [Codec].
func Marshal(v any) ([]byte, error) { return Codec.Marshal(v) }

// Unmarshal decodes CSV data into a pointer to a slice of structs using
// [Codec].
func Unmarshal(data []byte, v any) error { return Codec.Unmarshal(data, v) }

// FormulaPolicy controls how writers handle cells that spreadsheet
// applications (Excel, LibreOffice Calc, Google Sheets) may interpret as
// formulas.
type FormulaPolicy int

const (
	// EscapeFormulas prefixes text cells beginning with '=', '+', '-', '@',
	// '\t', or '\r' with a single quote ('\'') so spreadsheet applications
	// treat them as literal text. Typed Go numeric fields (integers and
	// floats), [time.Duration] values, and plain negative decimal numbers
	// (such as "-12.34") are never prefixed. EscapeFormulas is the default.
	EscapeFormulas FormulaPolicy = iota
	// AllowFormulas writes all cell values verbatim without prefixing. Use
	// AllowFormulas for lossless machine-to-machine CSV round-trips.
	AllowFormulas
	// RejectFormulas returns an error if any text cell begins with a formula
	// trigger character (excluding plain negative decimal numbers).
	RejectFormulas
)

// WriterConfig controls how CSV output is formatted.
type WriterConfig struct {
	// Comma is the field delimiter. Zero selects ','.
	Comma rune
	// UseCRLF uses \r\n as the line terminator instead of \n.
	UseCRLF bool
	// WriteBOM writes a UTF-8 byte order mark (EF BB BF) before the first
	// line so spreadsheet tools such as Microsoft Excel detect UTF-8
	// automatically.
	WriteBOM bool
	// NoHeader omits the header row.
	NoHeader bool
	// Formulas controls spreadsheet formula injection protection. Zero
	// selects [EscapeFormulas].
	Formulas FormulaPolicy
}

// ReaderConfig controls how CSV input is parsed.
type ReaderConfig struct {
	// Comma is the field delimiter. Zero selects ','.
	Comma rune
	// Comment, if non-zero, causes lines beginning with it (without preceding
	// whitespace) to be ignored.
	Comment rune
	// LazyQuotes allows bare quotes in unquoted fields and non-doubled quotes
	// in quoted fields.
	LazyQuotes bool
	// TrimLeadingSpace ignores leading whitespace in each field.
	TrimLeadingSpace bool
	// NoHeader treats the first row as data and maps columns to struct fields
	// in declaration order instead of matching a header row.
	NoHeader bool
	// StrictHeaders requires every CSV header column to match a struct field
	// and every non-pointer struct field to appear in the header. When false,
	// unknown columns are ignored and absent fields keep their zero value.
	// Duplicate header names are always rejected. Ignored when NoHeader is
	// true.
	StrictHeaders bool
	// MaxRowBytes bounds the byte length of any single CSV record, preventing
	// an unclosed quote or unbounded line from exhausting memory. Zero uses
	// 16 MiB.
	MaxRowBytes int64
	// MaxRows bounds the number of data rows read. Zero imposes no separate
	// row count limit.
	MaxRows int
}

// CodecConfig configures a codec created with [NewCodec].
type CodecConfig struct {
	// Writer controls how Marshal formats CSV.
	Writer WriterConfig
	// Reader controls how Unmarshal parses CSV.
	Reader ReaderConfig
	// MaxBytes bounds the memory that Unmarshal fills: the rows of the slice,
	// the values of pointer fields, and the bytes of string and []byte fields.
	// Zero allows the larger of 1 MiB and 64 times the input size. Use
	// [NewReader] for larger inputs; its memory follows the batch passed to
	// Read.
	MaxBytes int64
}

// NewCodec returns a [codec.Codec] with the supplied configuration. It returns
// an error if cfg.MaxBytes is negative or if cfg.Writer or cfg.Reader is
// invalid.
func NewCodec(cfg CodecConfig) (codec.Codec, error) {
	if cfg.MaxBytes < 0 {
		return nil, errors.New("csv: MaxBytes must be non-negative")
	}
	if _, err := validateWriterConfig(cfg.Writer); err != nil {
		return nil, err
	}
	if _, err := validateReaderConfig(cfg.Reader); err != nil {
		return nil, err
	}
	return fileCodec(cfg), nil
}

type fileCodec CodecConfig

func (fileCodec) ContentType() string { return "text/csv" }

func (c fileCodec) Marshal(v any) ([]byte, error) {
	rows := reflect.ValueOf(v)
	if rows.Kind() == reflect.Pointer && !rows.IsNil() && rows.Elem().Kind() == reflect.Slice {
		rows = rows.Elem()
	}
	if rows.Kind() != reflect.Slice {
		return nil, fmt.Errorf("csv: expected a slice, got %T: %w", v, codec.ErrUnsupportedType)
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
		return fmt.Errorf("csv: expected a pointer to a slice, got %T: %w", v, codec.ErrUnsupportedType)
	}
	sliceType := dest.Elem().Type()
	r, err := newRowReader(bytes.NewReader(data), sliceType.Elem(), c.Reader)
	if err != nil {
		return err
	}
	if c.MaxBytes > 0 {
		r.budget = limit.Budget(c.MaxBytes)
	} else {
		r.budget = limit.Destination(len(data), 0)
	}
	r.bounded = true
	rows := reflect.MakeSlice(sliceType, 0, 0)
	batch := reflect.MakeSlice(sliceType, 256, 256)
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

// RowError reports a CSV decoding failure at a specific data row and source
// line. Callers can inspect it with [errors.AsType] to report the failing line
// and column to end users. Every RowError matches [codec.ErrMalformed] with
// [errors.Is].
type RowError struct {
	// Row is the 1-based data row index (excluding the header row), or 0 for
	// header errors.
	Row int
	// Line is the 1-based source line number where the record starts, or 0 if
	// unavailable.
	Line int
	// Column is the header or field name associated with the error, if any.
	Column string
	// Err is the underlying cause.
	Err error
}

func (e *RowError) Error() string {
	switch {
	case e.Row == 0 && e.Column != "":
		return fmt.Sprintf("csv: header column %q: %v", e.Column, e.Err)
	case e.Row == 0 && e.Line > 0:
		return fmt.Sprintf("csv: header (line %d): %v", e.Line, e.Err)
	case e.Row == 0:
		return fmt.Sprintf("csv: header: %v", e.Err)
	case e.Line > 0 && e.Column != "":
		return fmt.Sprintf("csv: row %d (line %d) column %q: %v", e.Row, e.Line, e.Column, e.Err)
	case e.Line > 0:
		return fmt.Sprintf("csv: row %d (line %d): %v", e.Row, e.Line, e.Err)
	case e.Column != "":
		return fmt.Sprintf("csv: row %d column %q: %v", e.Row, e.Column, e.Err)
	default:
		return fmt.Sprintf("csv: row %d: %v", e.Row, e.Err)
	}
}

// Unwrap returns the underlying cause and [codec.ErrMalformed].
func (e *RowError) Unwrap() []error {
	return []error{e.Err, codec.ErrMalformed}
}

// classify marks decoding errors as malformed input while preserving io.EOF
// and failures of the underlying io.Reader.
func classify(err error) error {
	if _, ok := errors.AsType[*readError](err); ok || err == io.EOF {
		return err
	}
	return format.Malformed(err)
}

// Writer streams successive batches of typed rows as CSV.
type Writer[T any] struct {
	rows *rowWriter
}

// NewWriter creates a CSV writer for records of type T. It returns an error
// when w is nil, T is not a supported row type, or cfg is invalid. Call Close
// to flush buffered output (and write the header row if no rows were written).
func NewWriter[T any](w io.Writer, cfg WriterConfig) (*Writer[T], error) {
	rows, err := newRowWriter(w, reflect.TypeFor[T](), cfg)
	if err != nil {
		return nil, err
	}
	return &Writer[T]{rows: rows}, nil
}

// Write encodes and appends rows in order, returning the count accepted before
// any error.
func (w *Writer[T]) Write(rows []T) (int, error) {
	return w.rows.writeRows(reflect.ValueOf(rows))
}

// Flush flushes any buffered rows to the underlying writer.
func (w *Writer[T]) Flush() error {
	return w.rows.flush()
}

// Close writes the header if no rows were written yet, flushes buffered data,
// and marks the writer closed.
func (w *Writer[T]) Close() error {
	return w.rows.close()
}

// Reader streams successive batches of typed rows from CSV input.
type Reader[T any] struct {
	rows   *rowReader
	closed bool
}

// NewReader opens a CSV stream for records of type T. When cfg.NoHeader is
// false, NewReader reads and validates the header row immediately. A leading
// UTF-8 BOM is stripped automatically.
func NewReader[T any](r io.Reader, cfg ReaderConfig) (*Reader[T], error) {
	rows, err := newRowReader(r, reflect.TypeFor[T](), cfg)
	if err != nil {
		return nil, classify(err)
	}
	return &Reader[T]{rows: rows}, nil
}

// Headers returns a copy of the CSV header row, or nil when NoHeader is set.
func (r *Reader[T]) Headers() []string {
	if len(r.rows.headers) == 0 {
		return nil
	}
	out := make([]string, len(r.rows.headers))
	copy(out, r.rows.headers)
	return out
}

// Read fills rows and returns the count read. It may return rows and io.EOF
// together. Read holds only the current record and caller-provided batch in
// memory.
func (r *Reader[T]) Read(rows []T) (int, error) {
	if r.closed {
		return 0, errors.New("csv: reader is closed")
	}
	n, err := r.rows.read(reflect.ValueOf(rows))
	return n, classify(err)
}

// All returns an iterator over the remaining rows, read in batches. An error
// ends the iteration after yielding the zero row and the error; io.EOF ends it
// without an error. The iterator closes the reader when it finishes or breaks
// early, so the reader serves a single iteration.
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

// Close releases the reader's state; subsequent Read calls return an error.
// The caller owns the underlying io.Reader.
func (r *Reader[T]) Close() error {
	r.rows.cr, r.rows.br, r.rows.lim, r.closed = nil, nil, nil, true
	return nil
}
