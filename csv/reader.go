package csv

import (
	"bufio"
	"bytes"
	stdcsv "encoding/csv"
	"errors"
	"fmt"
	"io"
	"math"
	"reflect"
	"unicode/utf8"

	"github.com/luminyra/codec/internal/limit"
)

const readBufSize = 4096

// errRowTooLarge reports a single CSV record longer than MaxRowBytes.
var errRowTooLarge = errors.New("record exceeds MaxRowBytes")

// readError wraps a failure of the underlying io.Reader, which is distinct
// from malformed CSV input.
type readError struct{ err error }

func (e *readError) Error() string { return "csv: read: " + e.err.Error() }
func (e *readError) Unwrap() error { return e.err }

// limitedReader counts bytes read from the underlying io.Reader and aborts a
// single record read before bufio.Reader can buffer unbounded data.
type limitedReader struct {
	r     io.Reader
	total int64
	limit int64 // absolute byte ceiling for the current record
}

func (l *limitedReader) Read(p []byte) (int, error) {
	if l.total >= l.limit {
		return 0, errRowTooLarge
	}
	if rem := l.limit - l.total; int64(len(p)) > rem {
		p = p[:rem]
	}
	n, err := l.r.Read(p)
	l.total += int64(n)
	if err != nil && err != io.EOF {
		return n, &readError{err}
	}
	return n, err
}

// binding maps one CSV column index to its target struct field.
type binding struct {
	col      *column
	fieldIdx int
}

// rowReader reads rows of a reflected type. Reader[T] and Codec share it.
type rowReader struct {
	lim      *limitedReader
	br       *bufio.Reader
	cr       *stdcsv.Reader
	cfg      ReaderConfig
	rowType  reflect.Type
	rowSize  uintptr
	bindings []binding
	headers  []string
	rowNum   int // data rows decoded so far
	bounded  bool
	budget   limit.Budget
}

func newRowReader(r io.Reader, rowType reflect.Type, cfg ReaderConfig) (*rowReader, error) {
	cols, err := columnsOf(rowType, modeRead)
	if err != nil {
		return nil, err
	}
	if r == nil {
		return nil, errors.New("csv: reader must be non-nil")
	}
	cfg, err = validateReaderConfig(cfg)
	if err != nil {
		return nil, err
	}

	lim := &limitedReader{r: r, limit: capAdd(0, cfg.MaxRowBytes)}
	br := bufio.NewReaderSize(lim, readBufSize)

	// Automatically strip a leading UTF-8 BOM before handing the stream to
	// encoding/csv so quoted first fields (e.g. \xEF\xBB\xBF"id") parse cleanly.
	peek, err := br.Peek(len(utf8BOM))
	if err != nil && err != io.EOF && err != bufio.ErrBufferFull {
		return nil, err
	}
	if bytes.Equal(peek, utf8BOM) {
		_, _ = br.Discard(len(utf8BOM))
	}

	cr := stdcsv.NewReader(br)
	cr.Comma = cfg.Comma
	cr.Comment = cfg.Comment
	cr.LazyQuotes = cfg.LazyQuotes
	cr.TrimLeadingSpace = cfg.TrimLeadingSpace
	cr.ReuseRecord = true

	rowSize := rowType.Size()
	if rowType.Kind() == reflect.Pointer {
		rowSize += rowType.Elem().Size()
	}
	rowSize = max(rowSize, 1)

	rr := &rowReader{
		lim:     lim,
		br:      br,
		cr:      cr,
		cfg:     cfg,
		rowType: rowType,
		rowSize: rowSize,
	}

	if cfg.NoHeader {
		cr.FieldsPerRecord = len(cols)
		rr.bindings = make([]binding, len(cols))
		for i := range cols {
			rr.bindings[i] = binding{col: &cols[i], fieldIdx: i}
		}
		return rr, nil
	}

	if err := rr.readHeader(cols); err != nil {
		return nil, err
	}
	return rr, nil
}

func capAdd(base, maxRowBytes int64) int64 {
	const slack = readBufSize + 1
	if maxRowBytes > math.MaxInt64-slack || base > math.MaxInt64-slack-maxRowBytes {
		return math.MaxInt64
	}
	return base + maxRowBytes + slack
}

func (rr *rowReader) pos() int64 {
	return rr.lim.total - int64(rr.br.Buffered())
}

// readRecord reads one CSV record while enforcing MaxRowBytes.
func (rr *rowReader) readRecord(rowNum int) ([]string, error) {
	start := rr.pos()
	rr.lim.limit = capAdd(start, rr.cfg.MaxRowBytes)
	rec, err := rr.cr.Read()
	if err != nil {
		if err == io.EOF {
			return nil, io.EOF
		}
		if _, ok := errors.AsType[*readError](err); ok {
			return nil, err
		}
		if errors.Is(err, errRowTooLarge) {
			return nil, &RowError{Row: rowNum, Err: fmt.Errorf("record exceeds %d-byte limit", rr.cfg.MaxRowBytes)}
		}
		if pe, ok := errors.AsType[*stdcsv.ParseError](err); ok {
			line := pe.StartLine
			if line == 0 {
				line = pe.Line
			}
			return nil, &RowError{Row: rowNum, Line: line, Err: pe}
		}
		return nil, &RowError{Row: rowNum, Err: err}
	}
	if rr.pos()-start > rr.cfg.MaxRowBytes {
		line, _ := rr.cr.FieldPos(0)
		return nil, &RowError{Row: rowNum, Line: line, Err: fmt.Errorf("record exceeds %d-byte limit", rr.cfg.MaxRowBytes)}
	}
	return rec, nil
}

func (rr *rowReader) readHeader(cols []column) error {
	rec, err := rr.readRecord(0)
	if err == io.EOF {
		return &RowError{Row: 0, Err: errors.New("missing header row")}
	}
	if err != nil {
		return err
	}
	headerLine, _ := rr.cr.FieldPos(0)
	rr.headers = make([]string, len(rec))
	copy(rr.headers, rec)

	byName := make(map[string]*column, len(cols))
	for i := range cols {
		byName[cols[i].name] = &cols[i]
	}

	seen := make(map[string]bool, len(rr.headers))
	matched := make(map[string]bool, len(cols))
	for idx, name := range rr.headers {
		if !utf8.ValidString(name) {
			return &RowError{Row: 0, Line: headerLine, Column: name, Err: errors.New("invalid UTF-8")}
		}
		if seen[name] {
			return &RowError{Row: 0, Line: headerLine, Column: name, Err: errors.New("duplicate column")}
		}
		seen[name] = true
		col, ok := byName[name]
		if !ok {
			if rr.cfg.StrictHeaders {
				return &RowError{Row: 0, Line: headerLine, Column: name, Err: errors.New("unknown column")}
			}
			continue
		}
		matched[name] = true
		rr.bindings = append(rr.bindings, binding{col: col, fieldIdx: idx})
	}

	if rr.cfg.StrictHeaders {
		for i := range cols {
			if !cols[i].optional && !matched[cols[i].name] {
				return &RowError{Row: 0, Line: headerLine, Column: cols[i].name, Err: errors.New("missing required column")}
			}
		}
	}
	return nil
}

// read fills up to rows.Len() rows and returns the count read. It returns
// io.EOF when the stream ends.
func (rr *rowReader) read(rows reflect.Value) (int, error) {
	n := 0
	for n < rows.Len() {
		nextRow := rr.rowNum + 1
		rec, err := rr.readRecord(nextRow)
		if err != nil {
			return n, err
		}
		if rr.cfg.MaxRows > 0 && nextRow > rr.cfg.MaxRows {
			line, _ := rr.cr.FieldPos(0)
			return n, &RowError{Row: nextRow, Line: line, Err: fmt.Errorf("row count exceeds limit of %d", rr.cfg.MaxRows)}
		}
		if rr.bounded {
			if err := rr.budget.Charge(1, rr.rowSize); err != nil {
				return n, err
			}
		}
		row := rows.Index(n)
		if rr.rowType.Kind() == reflect.Pointer {
			row.Set(reflect.New(rr.rowType.Elem()))
			row = row.Elem()
		} else {
			row.SetZero()
		}
		for idx, cell := range rec {
			if !utf8.ValidString(cell) {
				line, _ := rr.cr.FieldPos(idx)
				colName := ""
				if idx < len(rr.headers) {
					colName = rr.headers[idx]
				}
				return n, &RowError{Row: nextRow, Line: line, Column: colName, Err: errors.New("invalid UTF-8")}
			}
		}
		for _, b := range rr.bindings {
			cell := rec[b.fieldIdx]
			if err := rr.assign(b.col, cell, row.FieldByIndex(b.col.index)); err != nil {
				if errors.Is(err, limit.ErrExceeded) {
					return n, err
				}
				line, _ := rr.cr.FieldPos(b.fieldIdx)
				return n, &RowError{Row: nextRow, Line: line, Column: b.col.name, Err: err}
			}
		}
		rr.rowNum = nextRow
		n++
	}
	return n, nil
}

func (rr *rowReader) assign(c *column, cell string, dst reflect.Value) error {
	if c.optional {
		if cell == "" {
			dst.SetZero()
			return nil
		}
		if rr.bounded {
			if err := rr.budget.Charge(1, c.elem.Size()); err != nil {
				return err
			}
		}
		dst.Set(reflect.New(c.elem))
		dst = dst.Elem()
	}
	if rr.bounded && (c.kind == kindString || c.kind == kindBytes) && len(cell) > 0 {
		if err := rr.budget.Charge(len(cell), 1); err != nil {
			return err
		}
	}
	return c.parseCell(dst, cell)
}
