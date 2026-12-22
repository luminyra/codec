package csv

import (
	"encoding"
	"errors"
	"fmt"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/luminyra/codec"
	"github.com/luminyra/codec/internal/fields"
)

var (
	timeType            = reflect.TypeFor[time.Time]()
	durationType        = reflect.TypeFor[time.Duration]()
	bytesType           = reflect.TypeFor[[]byte]()
	textMarshalerType   = reflect.TypeFor[encoding.TextMarshaler]()
	textUnmarshalerType = reflect.TypeFor[encoding.TextUnmarshaler]()
)

var utf8BOM = []byte{0xEF, 0xBB, 0xBF}

type colKind uint8

const (
	kindString colKind = iota
	kindBytes
	kindBool
	kindInt
	kindUint
	kindFloat
	kindTime
	kindDuration
	kindText
)

type colMode uint8

const (
	modeWrite colMode = iota
	modeRead
)

// column describes how one struct field maps to a CSV column.
type column struct {
	name      string
	index     []int
	optional  bool // pointer field: nil <-> ""
	omitEmpty bool // zero value <-> ""
	date      bool // time.Time formatted as YYYY-MM-DD
	elem      reflect.Type
	kind      colKind
}

// spec resolves csv tags. Untagged embedded structs promote their fields
// unless they have their own text encoding (such as time.Time or a
// TextMarshaler/TextUnmarshaler). DashOptions allows naming a column "-" via
// `csv:"-,"` while `csv:"-"` skips the field.
var spec = fields.Spec{
	Tag:         "csv",
	DashOptions: true,
	Promote: func(t reflect.Type) bool {
		return t != timeType &&
			!t.Implements(textMarshalerType) &&
			!reflect.PointerTo(t).Implements(textMarshalerType) &&
			!reflect.PointerTo(t).Implements(textUnmarshalerType)
	},
}

func unsupportedRow(t reflect.Type, format string, args ...any) error {
	return fmt.Errorf("csv: %v: %s: %w", t, fmt.Sprintf(format, args...), codec.ErrUnsupportedType)
}

// columnsOf derives the CSV columns of a row type (struct or pointer to
// struct) in struct declaration order.
func columnsOf(t reflect.Type, mode colMode) ([]column, error) {
	record := t
	if record.Kind() == reflect.Pointer {
		record = record.Elem()
	}
	if record.Kind() != reflect.Struct {
		return nil, fmt.Errorf("csv: expected a struct row, got %v: %w", t, codec.ErrUnsupportedType)
	}
	set := fields.Of(record, &spec)
	cols := make([]column, 0, len(set.ByName))
	for _, f := range set.ByName {
		if f.Ambiguous {
			return nil, unsupportedRow(t, "column %q is defined twice", f.Name)
		}
		c := column{name: f.Name, index: f.Index, elem: f.Field.Type}
		if c.elem.Kind() == reflect.Pointer {
			c.optional, c.elem = true, c.elem.Elem()
		}
		if err := c.classify(f.Options, mode); err != nil {
			return nil, unsupportedRow(t, "field %s: %v", f.Field.Name, err)
		}
		cols = append(cols, c)
	}
	if len(cols) == 0 {
		return nil, unsupportedRow(t, "no columns")
	}
	// Preserve struct declaration order, including promoted embedded fields.
	slices.SortFunc(cols, func(a, b column) int { return slices.Compare(a.index, b.index) })
	return cols, nil
}

func (c *column) classify(options []string, mode colMode) error {
	for _, o := range options {
		switch o {
		case "":
			// Allowed so `csv:"-,"` names a column "-".
		case "omitempty":
			c.omitEmpty = true
		case "date":
			if c.elem != timeType {
				return fmt.Errorf("option %q is only valid for time.Time", o)
			}
			c.date = true
		default:
			return fmt.Errorf("unknown option %q", o)
		}
	}
	switch {
	case c.elem == timeType:
		c.kind = kindTime
	case c.elem == durationType:
		c.kind = kindDuration
	case mode == modeWrite && (c.elem.Implements(textMarshalerType) || reflect.PointerTo(c.elem).Implements(textMarshalerType)):
		c.kind = kindText
	case mode == modeRead && reflect.PointerTo(c.elem).Implements(textUnmarshalerType):
		c.kind = kindText
	case c.elem == bytesType:
		c.kind = kindBytes
	default:
		switch c.elem.Kind() {
		case reflect.String:
			c.kind = kindString
		case reflect.Bool:
			c.kind = kindBool
		case reflect.Int, reflect.Int8, reflect.Int16, reflect.Int32, reflect.Int64:
			c.kind = kindInt
		case reflect.Uint, reflect.Uint8, reflect.Uint16, reflect.Uint32, reflect.Uint64:
			c.kind = kindUint
		case reflect.Float32, reflect.Float64:
			c.kind = kindFloat
		default:
			return fmt.Errorf("%v values are not supported", c.elem)
		}
	}
	return nil
}

// formatCell encodes a single struct field into its CSV cell text and reports
// whether the cell is subject to spreadsheet formula injection checks.
func (c *column) formatCell(v reflect.Value) (text string, checkFormula bool, err error) {
	if c.optional {
		if v.IsNil() {
			return "", false, nil
		}
		v = v.Elem()
	}
	if c.omitEmpty && isEmptyValue(v) {
		return "", false, nil
	}
	switch c.kind {
	case kindString:
		s := v.String()
		if !utf8.ValidString(s) {
			return "", false, errors.New("text is not valid UTF-8")
		}
		return s, true, nil
	case kindBytes:
		b := v.Bytes()
		if !utf8.Valid(b) {
			return "", false, errors.New("text is not valid UTF-8")
		}
		return string(b), true, nil
	case kindBool:
		return strconv.FormatBool(v.Bool()), false, nil
	case kindInt:
		return strconv.FormatInt(v.Int(), 10), false, nil
	case kindUint:
		return strconv.FormatUint(v.Uint(), 10), false, nil
	case kindFloat:
		return strconv.FormatFloat(v.Float(), 'g', -1, c.elem.Bits()), false, nil
	case kindDuration:
		return time.Duration(v.Int()).String(), false, nil
	case kindTime:
		tm := v.Interface().(time.Time)
		if c.date {
			return tm.Format(time.DateOnly), false, nil
		}
		if _, offset := tm.Zone(); offset%60 != 0 {
			return "", false, errors.New("RFC 3339 UTC offset must be a whole number of minutes")
		}
		b, err := tm.MarshalText()
		if err != nil {
			return "", false, err
		}
		return string(b), false, nil
	case kindText:
		tv := v
		if !c.elem.Implements(textMarshalerType) {
			tv = tv.Addr()
		}
		b, err := tv.Interface().(encoding.TextMarshaler).MarshalText()
		if err != nil {
			return "", false, fmt.Errorf("marshal %s: %w", c.elem, err)
		}
		if !utf8.Valid(b) {
			return "", false, errors.New("text is not valid UTF-8")
		}
		return string(b), true, nil
	}
	return "", false, fmt.Errorf("%v values are not supported", c.elem)
}

// parseCell decodes CSV cell text s into dst (already dereferenced when c.optional).
func (c *column) parseCell(dst reflect.Value, s string) error {
	if c.omitEmpty && s == "" {
		dst.SetZero()
		return nil
	}
	switch c.kind {
	case kindString:
		dst.SetString(s)
	case kindBytes:
		if len(s) == 0 {
			dst.SetBytes(nil)
		} else {
			dst.SetBytes([]byte(s))
		}
	case kindBool:
		b, err := strconv.ParseBool(s)
		if err != nil {
			return fmt.Errorf("invalid bool %q", s)
		}
		dst.SetBool(b)
	case kindInt:
		n, err := strconv.ParseInt(s, 10, c.elem.Bits())
		if err != nil {
			return numError(c.elem, s, err)
		}
		dst.SetInt(n)
	case kindUint:
		n, err := strconv.ParseUint(s, 10, c.elem.Bits())
		if err != nil {
			return numError(c.elem, s, err)
		}
		dst.SetUint(n)
	case kindFloat:
		f, err := parseFloat(s, c.elem.Bits())
		if err != nil {
			return numError(c.elem, s, err)
		}
		dst.SetFloat(f)
	case kindDuration:
		d, err := time.ParseDuration(s)
		if err != nil {
			return fmt.Errorf("invalid duration %q", s)
		}
		dst.SetInt(int64(d))
	case kindTime:
		if c.date {
			tm, err := time.Parse(time.DateOnly, s)
			if err != nil {
				return fmt.Errorf("invalid date %q: %w", s, err)
			}
			dst.Set(reflect.ValueOf(tm))
			return nil
		}
		var tm time.Time
		if err := tm.UnmarshalText([]byte(s)); err != nil {
			return fmt.Errorf("invalid time %q: %w", s, err)
		}
		if !strings.HasSuffix(s, "Z") && !strings.HasSuffix(s, "z") && len(s) >= 6 {
			// Time.UnmarshalText normalizes offsets such as +05:60 and +24:00.
			offset := s[len(s)-6:]
			if offset[1:3] > "23" || offset[4:] > "59" {
				return fmt.Errorf("invalid UTC offset %q", offset)
			}
		}
		dst.Set(reflect.ValueOf(tm))
	case kindText:
		p := reflect.New(c.elem)
		if err := p.Interface().(encoding.TextUnmarshaler).UnmarshalText([]byte(s)); err != nil {
			return fmt.Errorf("invalid %s %q: %w", c.elem, s, err)
		}
		dst.Set(p.Elem())
	}
	return nil
}

func isEmptyValue(v reflect.Value) bool {
	switch v.Kind() {
	case reflect.Slice, reflect.String:
		return v.Len() == 0
	default:
		return v.IsZero()
	}
}

// isFormulaCell reports whether s begins with a character that spreadsheet
// applications may interpret as a formula ('=', '+', '-', '@', '\t', or '\r'),
// while permitting plain negative decimal numbers such as "-42" or "-12.34".
func isFormulaCell(s string) bool {
	if s == "" {
		return false
	}
	switch s[0] {
	case '=', '+', '@', '\t', '\r':
		return true
	case '-':
		return !isNegativeNumber(s)
	default:
		return false
	}
}

// isNegativeNumber reports whether s is a plain negative decimal number
// matching ^-[0-9]+(\.[0-9]+)?$.
func isNegativeNumber(s string) bool {
	if len(s) < 2 || s[0] != '-' {
		return false
	}
	i := 1
	digits := 0
	for i < len(s) && s[i] >= '0' && s[i] <= '9' {
		i++
		digits++
	}
	if digits == 0 {
		return false
	}
	if i == len(s) {
		return true
	}
	if s[i] != '.' {
		return false
	}
	i++
	frac := 0
	for i < len(s) && s[i] >= '0' && s[i] <= '9' {
		i++
		frac++
	}
	return frac > 0 && i == len(s)
}

// parseFloat parses a floating-point literal and rejects nonzero values that
// underflow to zero.
func parseFloat(s string, bits int) (float64, error) {
	f, err := strconv.ParseFloat(s, bits)
	if f != 0 || err != nil {
		return f, err
	}
	exp := "eE"
	if unsigned := strings.TrimLeft(s, "+-"); strings.HasPrefix(unsigned, "0x") || strings.HasPrefix(unsigned, "0X") {
		exp = "pP"
	}
	mantissa := s
	if i := strings.IndexAny(s, exp); i >= 0 {
		mantissa = s[:i]
	}
	if strings.ContainsAny(mantissa, "123456789abcdefABCDEF") {
		return 0, &strconv.NumError{Func: "ParseFloat", Num: s, Err: strconv.ErrRange}
	}
	return f, nil
}

func numError(t reflect.Type, s string, err error) error {
	if errors.Is(err, strconv.ErrRange) {
		return fmt.Errorf("value %q out of range for %s", s, t)
	}
	return fmt.Errorf("invalid %s %q", t, s)
}

func validDelim(r rune) bool {
	return r != 0 && r != '"' && r != '\r' && r != '\n' && utf8.ValidRune(r) && r != utf8.RuneError
}

func validateWriterConfig(cfg WriterConfig) (WriterConfig, error) {
	if cfg.Comma == 0 {
		cfg.Comma = ','
	}
	if !validDelim(cfg.Comma) {
		return cfg, fmt.Errorf("csv: invalid delimiter %q", cfg.Comma)
	}
	if cfg.Formulas < EscapeFormulas || cfg.Formulas > RejectFormulas {
		return cfg, fmt.Errorf("csv: unknown formula policy %d", cfg.Formulas)
	}
	return cfg, nil
}

const defaultMaxRowBytes int64 = 16 << 20 // 16 MiB

func validateReaderConfig(cfg ReaderConfig) (ReaderConfig, error) {
	if cfg.Comma == 0 {
		cfg.Comma = ','
	}
	if !validDelim(cfg.Comma) {
		return cfg, fmt.Errorf("csv: invalid delimiter %q", cfg.Comma)
	}
	if cfg.Comment != 0 && (!validDelim(cfg.Comment) || cfg.Comment == cfg.Comma) {
		return cfg, fmt.Errorf("csv: invalid comment character %q", cfg.Comment)
	}
	if cfg.MaxRowBytes < 0 {
		return cfg, errors.New("csv: MaxRowBytes must be non-negative")
	}
	if cfg.MaxRowBytes == 0 {
		cfg.MaxRowBytes = defaultMaxRowBytes
	}
	if cfg.MaxRows < 0 {
		return cfg, errors.New("csv: MaxRows must be non-negative")
	}
	return cfg, nil
}
