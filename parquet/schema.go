package parquet

import (
	"fmt"
	"reflect"
	"time"

	"github.com/luminyra/codec"
	"github.com/luminyra/codec/internal/fields"
)

// Converted (legacy) types and logical type union field IDs used here.
const (
	convUTF8            = 0
	convDate            = 6
	convTimestampMillis = 9
	convTimestampMicros = 10
	convUint8           = 11
	convUint16          = 12
	convUint32          = 13
	convUint64          = 14
	convInt8            = 15
	convInt16           = 16
	convInt32           = 17
	convInt64           = 18

	logicalString    = 1
	logicalDate      = 6
	logicalTimestamp = 8
	logicalInteger   = 10
)

type timeUnit int

const (
	unitNone timeUnit = iota
	unitMillis
	unitMicros
	unitNanos
)

var (
	timeType     = reflect.TypeFor[time.Time]()
	durationType = reflect.TypeFor[time.Duration]()
)

// column describes how one struct field is stored.
type column struct {
	name     string
	index    []int
	optional bool         // a pointer field: nil is null
	elem     reflect.Type // the field type without the pointer
	phys     int
	length   int // FIXED_LEN_BYTE_ARRAY size
	unit     timeUnit
	date     bool
	bits     int  // integer width for the INTEGER logical type, or zero
	unsigned bool // unsigned integer
}

func unsupportedRow(t reflect.Type, format string, args ...any) error {
	return fmt.Errorf("parquet: %v: %s: %w", t, fmt.Sprintf(format, args...), codec.ErrUnsupportedType)
}

// spec reads parquet tags, whose options choose the representation, so
// "-,date" names a column "-". Embedded structs are fields of their own.
var spec = fields.Spec{Tag: "parquet", DashOptions: true}

// columnsOf derives the columns of a row type: a struct or pointer to a
// struct whose exported fields are flat values or pointers to them.
func columnsOf(t reflect.Type) ([]column, error) {
	record := t
	if record.Kind() == reflect.Pointer {
		record = record.Elem()
	}
	if record.Kind() != reflect.Struct {
		return nil, fmt.Errorf("parquet: expected a struct row, got %v: %w", t, codec.ErrUnsupportedType)
	}
	var cols []column
	seen := map[string]bool{}
	for _, f := range fields.Of(record, &spec).List {
		c := column{name: f.Name, index: f.Index, elem: f.Field.Type}
		if seen[c.name] {
			return nil, unsupportedRow(t, "column %q is defined twice", c.name)
		}
		seen[c.name] = true
		if c.elem.Kind() == reflect.Pointer {
			c.optional, c.elem = true, c.elem.Elem()
		}
		if err := c.physical(f.Options); err != nil {
			return nil, unsupportedRow(t, "field %s: %v", f.Field.Name, err)
		}
		cols = append(cols, c)
	}
	if len(cols) == 0 {
		return nil, unsupportedRow(t, "no columns")
	}
	return cols, nil
}

// physical chooses the physical and logical type of a field from its Go type
// and tag options.
func (c *column) physical(options []string) error {
	if c.elem == timeType {
		c.phys, c.unit = typeInt64, unitMicros
		for _, o := range options {
			switch o {
			case "timestamp(millisecond)":
				c.unit = unitMillis
			case "timestamp(microsecond)":
				c.unit = unitMicros
			case "timestamp(nanosecond)":
				c.unit = unitNanos
			case "date":
				c.phys, c.unit, c.date = typeInt32, unitNone, true
			default:
				return fmt.Errorf("unknown option %q", o)
			}
		}
		return nil
	}
	if len(options) > 0 {
		return fmt.Errorf("unknown option %q", options[0])
	}
	switch c.elem.Kind() {
	case reflect.Bool:
		c.phys = typeBoolean
	case reflect.Int8, reflect.Int16:
		c.phys, c.bits = typeInt32, c.elem.Bits()
	case reflect.Int32:
		c.phys = typeInt32
	case reflect.Int, reflect.Int64:
		c.phys = typeInt64
	case reflect.Uint8, reflect.Uint16, reflect.Uint32:
		c.phys, c.bits, c.unsigned = typeInt32, c.elem.Bits(), true
	case reflect.Uint, reflect.Uint64:
		c.phys, c.bits, c.unsigned = typeInt64, 64, true
	case reflect.Float32:
		c.phys = typeFloat
	case reflect.Float64:
		c.phys = typeDouble
	case reflect.String:
		c.phys = typeByteArray
	case reflect.Slice:
		if c.elem.Elem().Kind() != reflect.Uint8 {
			return fmt.Errorf("repeated values are not supported")
		}
		c.phys = typeByteArray
	case reflect.Array:
		if c.elem.Elem().Kind() != reflect.Uint8 {
			return fmt.Errorf("arrays other than [N]byte are not supported")
		}
		c.phys, c.length = typeFixed, c.elem.Len()
	default:
		return fmt.Errorf("%v values are not supported", c.elem)
	}
	return nil
}

// writeElement appends the SchemaElement of c.
func (c *column) writeElement(w *thriftWriter) {
	w.begin()
	w.i32(1, int32(c.phys))
	if c.phys == typeFixed {
		w.i32(2, int32(c.length))
	}
	repetition := int32(0)
	if c.optional {
		repetition = 1
	}
	w.i32(3, repetition)
	w.binary(4, []byte(c.name))
	converted, logical := int32(-1), func() {}
	switch {
	case c.elem.Kind() == reflect.String:
		converted = convUTF8
		logical = func() { w.structField(logicalString); w.end() }
	case c.date:
		converted = convDate
		logical = func() { w.structField(logicalDate); w.end() }
	case c.unit != unitNone:
		converted = map[timeUnit]int32{unitMillis: convTimestampMillis, unitMicros: convTimestampMicros, unitNanos: -1}[c.unit]
		logical = func() {
			w.structField(logicalTimestamp)
			w.bool(1, true)
			w.structField(2)
			w.structField(int16(c.unit)) // MILLIS=1, MICROS=2, NANOS=3
			w.end()
			w.end()
			w.end()
		}
	case c.bits != 0:
		converted = intConverted(c.bits, c.unsigned)
		logical = func() {
			w.structField(logicalInteger)
			w.field(1, tByte)
			w.buf = append(w.buf, byte(c.bits))
			w.bool(2, !c.unsigned)
			w.end()
		}
	}
	if converted >= 0 {
		w.i32(6, converted)
	}
	if converted >= 0 || c.unit == unitNanos {
		w.structField(10)
		logical()
		w.end()
	}
	w.end()
}

func intConverted(bits int, unsigned bool) int32 {
	base := int32(convInt8)
	if unsigned {
		base = convUint8
	}
	return base + map[int]int32{8: 0, 16: 1, 32: 2, 64: 3}[bits]
}
