package avro

import (
	"errors"
	"fmt"
	"math"
	"math/big"
	"reflect"
	"slices"
	"strings"
	"time"

	"github.com/luminyra/codec"
	"github.com/luminyra/codec/internal/limit"
)

type encoder struct {
	buf           []byte
	maxCollection int // items of an array of zero-width items
}

func (e *encoder) long(v int64) {
	u := uint64(v<<1) ^ uint64(v>>63)
	for u >= 0x80 {
		e.buf = append(e.buf, byte(u)|0x80)
		u >>= 7
	}
	e.buf = append(e.buf, byte(u))
}

func (e *encoder) bytes(b []byte) {
	e.long(int64(len(b)))
	e.buf = append(e.buf, b...)
}

// indirect follows interfaces and pointers. A nil value yields an invalid
// Value. It reports false for a chain longer than the nesting limit, which
// only a cyclic value such as an interface holding a pointer to itself forms.
func indirect(v reflect.Value) (reflect.Value, bool) {
	for range limit.MaxDepth {
		if !v.IsValid() || (v.Kind() != reflect.Interface && v.Kind() != reflect.Pointer) {
			return v, true
		}
		if v.IsNil() {
			return reflect.Value{}, true
		}
		v = v.Elem()
	}
	return v, false
}

func unsupported(s *schema, v reflect.Value) error {
	if !v.IsValid() {
		return fmt.Errorf("avro: cannot encode nil as %s: %w", s.display(), codec.ErrUnsupportedType)
	}
	return fmt.Errorf("avro: cannot encode %v as %s: %w", v.Type(), s.display(), codec.ErrUnsupportedType)
}

// encode appends the binary encoding of v with schema s. Depth counts the
// enclosing records, arrays and maps, which bounds cyclic values.
func (e *encoder) encode(s *schema, v reflect.Value, depth int) error {
	v, ok := indirect(v)
	if !ok || depth > limit.MaxDepth {
		return errDepth
	}
	if v.Kind() == reflect.Struct && v.Type() == unionType {
		return e.explicit(s, v, depth)
	}
	if s.kind == kindUnion {
		return e.union(s, v, depth)
	}
	if !v.IsValid() {
		if s.kind == kindNull {
			return nil
		}
		return unsupported(s, v)
	}
	if s.logical != "" {
		if ok, err := e.logical(s, v); ok || err != nil {
			return err
		}
	}
	switch s.kind {
	case kindBoolean:
		if v.Kind() == reflect.Bool {
			b := byte(0)
			if v.Bool() {
				b = 1
			}
			e.buf = append(e.buf, b)
			return nil
		}
	case kindInt, kindLong:
		n, ok := integer(v)
		if ok && (s.kind == kindLong || n == int64(int32(n))) {
			e.long(n)
			return nil
		}
		if ok {
			return fmt.Errorf("avro: %d overflows int", n)
		}
	case kindFloat:
		if v.CanFloat() {
			e.buf = appendUint(e.buf, uint64(math.Float32bits(float32(v.Float()))), 4)
			return nil
		}
	case kindDouble:
		if v.CanFloat() {
			e.buf = appendUint(e.buf, math.Float64bits(v.Float()), 8)
			return nil
		}
	case kindString:
		if v.Kind() == reflect.String {
			e.bytes([]byte(v.String()))
			return nil
		}
	case kindBytes:
		if b, ok := byteSlice(v); ok {
			e.bytes(b)
			return nil
		}
	case kindFixed:
		if b, ok := byteSlice(v); ok && len(b) == s.size {
			e.buf = append(e.buf, b...)
			return nil
		}
	case kindEnum:
		if v.Kind() == reflect.String {
			i := slices.Index(s.symbols, v.String())
			if i < 0 {
				return fmt.Errorf("avro: %q is not a symbol of enum %s", v.String(), s.name)
			}
			e.long(int64(i))
			return nil
		}
	case kindRecord:
		return e.record(s, v, depth)
	case kindArray:
		if v.Kind() == reflect.Slice || v.Kind() == reflect.Array {
			if v.Len() > e.maxCollection && zeroWidth(s.items, map[*schema]bool{}) {
				return fmt.Errorf("avro: array of %d zero-width items exceeds the limit of %d items", v.Len(), e.maxCollection)
			}
			if v.Len() > 0 {
				e.long(int64(v.Len()))
				for i := range v.Len() {
					if err := e.encode(s.items, v.Index(i), depth+1); err != nil {
						return err
					}
				}
			}
			e.long(0)
			return nil
		}
	case kindMap:
		if v.Kind() == reflect.Map && v.Type().Key().Kind() == reflect.String {
			if v.Len() > 0 {
				e.long(int64(v.Len()))
				keys := v.MapKeys()
				slices.SortFunc(keys, func(a, b reflect.Value) int { return strings.Compare(a.String(), b.String()) })
				for _, k := range keys {
					e.bytes([]byte(k.String()))
					if err := e.encode(s.values, v.MapIndex(k), depth+1); err != nil {
						return err
					}
				}
			}
			e.long(0)
			return nil
		}
	}
	return unsupported(s, v)
}

func appendUint(buf []byte, u uint64, n int) []byte {
	for range n {
		buf = append(buf, byte(u))
		u >>= 8
	}
	return buf
}

func integer(v reflect.Value) (int64, bool) {
	switch {
	case v.CanInt():
		return v.Int(), true
	case v.CanUint() && v.Uint() <= math.MaxInt64:
		return int64(v.Uint()), true
	}
	return 0, false
}

func byteSlice(v reflect.Value) ([]byte, bool) {
	switch {
	case v.Kind() == reflect.Slice && v.Type().Elem().Kind() == reflect.Uint8:
		return v.Bytes(), true
	case v.Kind() == reflect.Array && v.Type().Elem().Kind() == reflect.Uint8:
		b := make([]byte, v.Len())
		reflect.Copy(reflect.ValueOf(b), v)
		return b, true
	}
	return nil, false
}

// union selects the branch for v: null for nil, otherwise a branch of v's own
// type, then any other branch that holds v without loss. A [Union] value
// selects its branch before this rule applies. Within each group the
// schema order decides. Without the preference, ["float","double"] would
// round a float64 to float32, and a record branch with fewer fields than the
// struct would drop the rest.
func (e *encoder) union(s *schema, v reflect.Value, depth int) error {
	var order []int
	for _, own := range []bool{true, false} {
		for i, b := range s.branches {
			if b.kind == kindNull {
				if !v.IsValid() && own {
					order = append(order, i)
				}
				continue
			}
			if v.IsValid() && ownBranch(b, v) == own && (own || lossless(b, v)) {
				order = append(order, i)
			}
		}
	}
	var errs []error
	for _, i := range order {
		mark := len(e.buf)
		e.long(int64(i))
		err := e.encode(s.branches[i], v, depth)
		if err == nil {
			return nil
		}
		e.buf = e.buf[:mark]
		errs = append(errs, err)
	}
	return errors.Join(append([]error{unsupported(s, v)}, errs...)...)
}

// ownBranch reports whether branch b is the natural schema of v's Go type:
// a record named like the struct type, float for float32 and double for
// float64, int for integers of up to 32 bits and long for wider ones, the
// logical types of time.Time, time.Duration and big.Rat, and so on.
func ownBranch(b *schema, v reflect.Value) bool {
	switch v.Type() {
	case timeType:
		return b.logical == "date" || strings.Contains(b.logical, "timestamp-")
	case durationType:
		return b.logical == "time-millis" || b.logical == "time-micros"
	case ratType:
		return b.logical == "decimal"
	}
	k := v.Kind()
	switch b.kind {
	case kindBoolean:
		return k == reflect.Bool
	case kindInt:
		return k == reflect.Int8 || k == reflect.Int16 || k == reflect.Int32 || k == reflect.Uint8 || k == reflect.Uint16
	case kindLong:
		return k == reflect.Int || k == reflect.Int64 || k == reflect.Uint || k == reflect.Uint32 || k == reflect.Uint64
	case kindFloat:
		return k == reflect.Float32
	case kindDouble:
		return k == reflect.Float64
	case kindString:
		return k == reflect.String
	case kindEnum:
		return k == reflect.String && slices.Contains(b.symbols, v.String())
	case kindBytes:
		return k == reflect.Slice && v.Type().Elem().Kind() == reflect.Uint8
	case kindFixed:
		return k == reflect.Array && v.Type().Elem().Kind() == reflect.Uint8 && v.Len() == b.size
	case kindRecord:
		return k == reflect.Struct && v.Type().Name() == shortName(b.name)
	case kindArray:
		return (k == reflect.Slice || k == reflect.Array) && v.Type().Elem().Kind() != reflect.Uint8
	case kindMap:
		return k == reflect.Map
	}
	return false
}

// lossless reports whether branch b can hold v without rounding or dropping
// data, where encoding alone would not fail: a float branch holds a float64
// only if float32 represents it, and a record holds a struct or map only if
// the record has a field for each of its fields or keys.
func lossless(b *schema, v reflect.Value) bool {
	switch {
	case b.kind == kindFloat && v.CanFloat():
		f := v.Float()
		return float64(float32(f)) == f || f != f
	case b.kind == kindRecord && v.Kind() == reflect.Struct:
		index, _ := fieldsOf(v.Type()) // encoding reports the error
		for name := range index {
			if !slices.ContainsFunc(b.fields, func(f *field) bool { return f.name == name }) {
				return false
			}
		}
	case b.kind == kindRecord && v.Kind() == reflect.Map && v.Type().Key().Kind() == reflect.String:
		for it := v.MapRange(); it.Next(); {
			if !slices.ContainsFunc(b.fields, func(f *field) bool { return f.name == it.Key().String() }) {
				return false
			}
		}
	}
	return true
}

func (e *encoder) record(s *schema, v reflect.Value, depth int) error {
	var lookup func(name string) (reflect.Value, bool)
	switch {
	case v.Kind() == reflect.Struct:
		index, err := fieldsOf(v.Type())
		if err != nil {
			return err
		}
		lookup = func(name string) (reflect.Value, bool) {
			field, ok := index[name]
			if !ok {
				return reflect.Value{}, false
			}
			f, err := v.FieldByIndexErr(field.Index)
			return f, err == nil
		}
	case v.Kind() == reflect.Map && v.Type().Key().Kind() == reflect.String:
		lookup = func(name string) (reflect.Value, bool) {
			f := v.MapIndex(reflect.ValueOf(name).Convert(v.Type().Key()))
			return f, f.IsValid()
		}
	default:
		return unsupported(s, v)
	}
	for _, f := range s.fields {
		fv, ok := lookup(f.name)
		if !ok {
			def, ok := f.def.Get()
			if !ok {
				return fmt.Errorf("avro: record %s requires field %s", s.name, f.name)
			}
			fv = reflect.ValueOf(natural(f.typ, def))
		}
		if err := e.encode(f.typ, fv, depth+1); err != nil {
			return inField(err, s.name, f.name, -1)
		}
	}
	return nil
}

// logical encodes Go types that carry a logical type's meaning. It reports
// false when v should be encoded as the underlying type instead.
func (e *encoder) logical(s *schema, v reflect.Value) (bool, error) {
	if v.Type() == timeType {
		t := v.Interface().(time.Time)
		switch s.logical {
		case "date":
			y, m, d := t.Date()
			days := time.Date(y, m, d, 0, 0, 0, 0, time.UTC).Unix() / 86400
			if days != int64(int32(days)) {
				return true, fmt.Errorf("avro: date %v out of range", t)
			}
			e.long(days)
		case "timestamp-millis", "local-timestamp-millis":
			e.long(t.UnixMilli())
		case "timestamp-micros", "local-timestamp-micros":
			e.long(t.UnixMicro())
		case "timestamp-nanos", "local-timestamp-nanos":
			if !time.Unix(0, t.UnixNano()).Equal(t) {
				return true, fmt.Errorf("avro: %v is outside the range of nanosecond timestamps, 1677 to 2262", t)
			}
			e.long(t.UnixNano())
		default:
			return false, nil
		}
		return true, nil
	}
	if v.Type() == durationType {
		d := time.Duration(v.Int())
		switch s.logical {
		case "time-millis":
			if ms := d.Milliseconds(); ms != int64(int32(ms)) {
				return true, fmt.Errorf("avro: time-millis %v out of range", d)
			}
			e.long(d.Milliseconds())
		case "time-micros":
			e.long(d.Microseconds())
		default:
			return false, nil
		}
		return true, nil
	}
	if v.Type() == ratType && s.logical == "decimal" {
		r := v.Interface().(big.Rat)
		b, err := decimalBytes(s, &r)
		if err != nil {
			return true, err
		}
		if s.kind == kindBytes {
			e.bytes(b)
		} else {
			e.buf = append(e.buf, b...)
		}
		return true, nil
	}
	return false, nil
}

// decimalBytes returns the big-endian two's-complement unscaled value of r.
func decimalBytes(s *schema, r *big.Rat) ([]byte, error) {
	scaled := new(big.Rat).Mul(r, new(big.Rat).SetInt(new(big.Int).Exp(big.NewInt(10), big.NewInt(int64(s.scale)), nil)))
	if !scaled.IsInt() {
		return nil, fmt.Errorf("avro: %s has more than %d decimal places", r.FloatString(s.scale+1), s.scale)
	}
	n := new(big.Int).Set(scaled.Num())
	if len(new(big.Int).Abs(n).String()) > s.precision {
		return nil, fmt.Errorf("avro: %s exceeds precision %d", r.FloatString(s.scale), s.precision)
	}
	size := s.size
	if s.kind == kindBytes {
		// The shortest two's-complement form keeps one sign bit.
		magnitude := n
		if n.Sign() < 0 {
			magnitude = new(big.Int).Not(n) // -n-1
		}
		size = magnitude.BitLen()/8 + 1
	}
	b := make([]byte, size)
	if n.Sign() >= 0 {
		n.FillBytes(b)
		return b, nil
	}
	// Two's complement of a negative value: 2^(8·size) + n.
	new(big.Int).Add(new(big.Int).Lsh(big.NewInt(1), uint(8*size)), n).FillBytes(b)
	return b, nil
}
