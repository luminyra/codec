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

type encoder struct{ buf []byte }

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

// union selects the first branch that accepts v: null for nil, otherwise the
// first branch that encodes it without error.
func (e *encoder) union(s *schema, v reflect.Value, depth int) error {
	var errs []error
	for i, b := range s.branches {
		if !v.IsValid() && b.kind != kindNull {
			continue
		}
		if v.IsValid() && b.kind == kindNull {
			continue
		}
		mark := len(e.buf)
		e.long(int64(i))
		err := e.encode(b, v, depth)
		if err == nil {
			return nil
		}
		e.buf = e.buf[:mark]
		errs = append(errs, err)
	}
	return errors.Join(append([]error{unsupported(s, v)}, errs...)...)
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
