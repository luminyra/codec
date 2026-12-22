package csv

import (
	stdcsv "encoding/csv"
	"errors"
	"fmt"
	"io"
	"reflect"

	"github.com/luminyra/codec"
)

// rowWriter writes rows of a reflected type. Writer[T] and Codec share it.
type rowWriter struct {
	out     io.Writer
	cw      *stdcsv.Writer
	cfg     WriterConfig
	cols    []column
	record  []string
	started bool
	closed  bool
	written int
	err     error
}

func newRowWriter(out io.Writer, rowType reflect.Type, cfg WriterConfig) (*rowWriter, error) {
	if out == nil {
		return nil, errors.New("csv: writer must be non-nil")
	}
	cfg, err := validateWriterConfig(cfg)
	if err != nil {
		return nil, err
	}
	cols, err := columnsOf(rowType, modeWrite)
	if err != nil {
		return nil, err
	}
	cw := stdcsv.NewWriter(out)
	cw.Comma = cfg.Comma
	cw.UseCRLF = cfg.UseCRLF
	return &rowWriter{
		out:    out,
		cw:     cw,
		cfg:    cfg,
		cols:   cols,
		record: make([]string, len(cols)),
	}, nil
}

func (w *rowWriter) start() error {
	if w.err != nil {
		return w.err
	}
	if w.started {
		return nil
	}
	w.started = true
	if w.cfg.WriteBOM {
		if _, err := w.out.Write(utf8BOM); err != nil {
			w.err = err
			return err
		}
	}
	if !w.cfg.NoHeader {
		for i, c := range w.cols {
			w.record[i] = c.name
		}
		if err := w.cw.Write(w.record); err != nil {
			w.err = err
			return err
		}
	}
	return nil
}

func (w *rowWriter) writeRows(rows reflect.Value) (int, error) {
	if w.closed {
		return 0, errors.New("csv: writer is closed")
	}
	if w.err != nil {
		return 0, w.err
	}
	// Check pointer rows up front so a nil element does not leave partial
	// output when it is the first thing written.
	for i := range rows.Len() {
		row := rows.Index(i)
		if row.Kind() == reflect.Pointer && row.IsNil() {
			return 0, fmt.Errorf("csv: row %d is nil: %w", w.written+i+1, codec.ErrUnsupportedType)
		}
	}
	if rows.Len() == 0 {
		return 0, nil
	}
	if err := w.start(); err != nil {
		return 0, err
	}
	for i := range rows.Len() {
		row := reflect.Indirect(rows.Index(i))
		rowNum := w.written + 1
		for c := range w.cols {
			col := &w.cols[c]
			text, checkFormula, err := col.formatCell(row.FieldByIndex(col.index))
			if err != nil {
				return i, fmt.Errorf("csv: row %d column %q: %w", rowNum, col.name, err)
			}
			if checkFormula && w.cfg.Formulas != AllowFormulas && isFormulaCell(text) {
				if w.cfg.Formulas == RejectFormulas {
					return i, fmt.Errorf("csv: row %d column %q: cell value %q begins with a formula trigger", rowNum, col.name, text)
				}
				text = "'" + text
			}
			w.record[c] = text
		}
		if err := w.cw.Write(w.record); err != nil {
			w.err = err
			return i, err
		}
		w.written++
	}
	return rows.Len(), nil
}

func (w *rowWriter) flush() error {
	if w.closed {
		return errors.New("csv: writer is closed")
	}
	if w.err != nil {
		return w.err
	}
	w.cw.Flush()
	if err := w.cw.Error(); err != nil {
		w.err = err
		return err
	}
	return nil
}

func (w *rowWriter) close() error {
	if w.closed {
		return errors.New("csv: writer is closed")
	}
	w.closed = true
	if w.err != nil {
		return w.err
	}
	if err := w.start(); err != nil {
		return err
	}
	w.cw.Flush()
	if err := w.cw.Error(); err != nil {
		w.err = err
		return err
	}
	return nil
}
