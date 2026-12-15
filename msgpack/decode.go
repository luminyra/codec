package msgpack

import (
	"encoding"
	"errors"
	"fmt"
	"math"
	"reflect"
	"slices"
	"strings"
	"time"

	"github.com/luminyra/codec"
	"github.com/luminyra/codec/internal/format"
	"github.com/luminyra/codec/internal/limit"
)

// Unmarshal reads one complete MessagePack value into a non-nil pointer.
// Unknown struct fields are ignored. Binary values support
// encoding.BinaryUnmarshaler. An empty interface receives native Go scalars,
// []byte, time.Time, []any, map[string]any, or an anonymous extension value
// of the form struct{ Type int8; Data []byte }. Maps with non-string or
// repeated keys retain all entries in an opaque value that Marshal accepts.
// An integer is stored in a float field that represents it exactly, since
// senders such as JavaScript encode whole numbers as integers.
//
// A target that is not a non-nil pointer, or a field type that MessagePack
// cannot hold, returns an error matching [codec.ErrUnsupportedType]. Other
// errors match [codec.ErrMalformed].
func Unmarshal(data []byte, v any) error {
	return UnmarshalWithBudget(data, v, 0)
}

// UnmarshalWithBudget scales the typed allocation limit by multiplier
// times the encoded size, with a 1 MiB floor. Zero selects 64.
func UnmarshalWithBudget(data []byte, v any, multiplier uint64) error {
	dst := reflect.ValueOf(v)
	if dst.Kind() != reflect.Pointer || dst.IsNil() {
		return fmt.Errorf("msgpack: decode requires a non-nil pointer, got %T: %w", v, codec.ErrUnsupportedType)
	}
	in := input(data)
	x, err := in.value(0)
	if err != nil {
		return format.Malformed(fmt.Errorf("msgpack: byte %d: %w", len(data)-len(in), err))
	}
	if len(in) != 0 {
		return format.Malformed(errors.New("msgpack: trailing data"))
	}
	a := assigner{limit.Destination(len(data), multiplier)}
	return format.Malformed(a.assign(dst.Elem(), x, 0))
}

type assigner struct{ limit.Budget }

func (a *assigner) assign(dst reflect.Value, x any, depth int) error {
	if depth > maxDepth {
		return errors.New("msgpack: destination nesting limit exceeded")
	}
	if x == nil {
		dst.SetZero()
		return nil
	}
	if dst.Kind() == reflect.Interface && dst.NumMethod() == 0 {
		dst.Set(reflect.ValueOf(generic(x)))
		return nil
	}
	if dst.Kind() == reflect.Pointer {
		if dst.IsNil() {
			if err := a.Charge(1, dst.Type().Elem().Size()); err != nil {
				return err
			}
			dst.Set(reflect.New(dst.Type().Elem()))
		}
		return a.assign(dst.Elem(), x, depth+1)
	}
	if dst.Type() == reflect.TypeFor[time.Time]() || dst.Type() == reflect.TypeFor[extension]() {
		if reflect.TypeOf(x) != dst.Type() {
			return fmt.Errorf("msgpack: cannot store %T in %s", x, dst.Type())
		}
		dst.Set(reflect.ValueOf(x))
		return nil
	}
	if u, ok := dst.Addr().Interface().(encoding.BinaryUnmarshaler); ok {
		if b, ok := x.([]byte); ok {
			return u.UnmarshalBinary(b)
		}
		return fmt.Errorf("msgpack: %s expects binary data", dst.Type())
	}
	switch n := x.(type) {
	case uint64:
		if dst.CanUint() && !dst.OverflowUint(n) {
			dst.SetUint(n)
			return nil
		}
		if dst.CanInt() && n <= math.MaxInt64 && !dst.OverflowInt(int64(n)) {
			dst.SetInt(int64(n))
			return nil
		}
		if f := floatOf(dst, float64(n), float32(n)); dst.CanFloat() && f < 0x1p64 && uint64(f) == n {
			dst.SetFloat(f)
			return nil
		}
	case int64:
		if dst.CanInt() && !dst.OverflowInt(n) {
			dst.SetInt(n)
			return nil
		}
		if dst.CanUint() && n >= 0 && !dst.OverflowUint(uint64(n)) {
			dst.SetUint(uint64(n))
			return nil
		}
		if f := floatOf(dst, float64(n), float32(n)); dst.CanFloat() && f < 0x1p63 && int64(f) == n {
			dst.SetFloat(f)
			return nil
		}
	case float32, float64:
		f := reflect.ValueOf(n).Float()
		if dst.CanFloat() && !dst.OverflowFloat(f) {
			dst.SetFloat(f)
			return nil
		}
	case bool:
		if dst.Kind() == reflect.Bool {
			dst.SetBool(n)
			return nil
		}
	case string:
		if dst.Kind() == reflect.String {
			dst.SetString(n)
			return nil
		}
	case []byte:
		if dst.Kind() == reflect.Slice && dst.Type().Elem().Kind() == reflect.Uint8 {
			dst.SetBytes(n)
			return nil
		}
	case []any:
		switch dst.Kind() {
		case reflect.Slice:
			if err := a.Charge(len(n), dst.Type().Elem().Size()); err != nil {
				return err
			}
			dst.Set(reflect.MakeSlice(dst.Type(), len(n), len(n)))
		case reflect.Array:
			if dst.Len() != len(n) {
				return fmt.Errorf("msgpack: array length %d, want %d", len(n), dst.Len())
			}
		default:
			return fmt.Errorf("msgpack: cannot store an array in %s", dst.Type())
		}
		for i, item := range n {
			if err := a.assign(dst.Index(i), item, depth+1); err != nil {
				return fmt.Errorf("msgpack: index %d: %w", i, err)
			}
		}
		return nil
	case pairs:
		switch dst.Kind() {
		case reflect.Struct:
			return a.assignStruct(dst, n, depth)
		case reflect.Map:
			return a.assignMap(dst, n, depth)
		}
	}
	switch dst.Kind() {
	case reflect.Chan, reflect.Func, reflect.Complex64, reflect.Complex128, reflect.UnsafePointer:
		return fmt.Errorf("msgpack: cannot store %T in %s: %w", x, dst.Type(), codec.ErrUnsupportedType)
	}
	return fmt.Errorf("msgpack: cannot store %T in %s", x, dst.Type())
}

// floatOf returns an integer as the float type of dst, rounded to float32
// for a float32 field, so the caller can check that it is exact.
func floatOf(dst reflect.Value, f64 float64, f32 float32) float64 {
	if dst.Kind() == reflect.Float32 {
		return float64(f32)
	}
	return f64
}

func (a *assigner) assignStruct(dst reflect.Value, items pairs, depth int) error {
	fields, err := fieldsOf(dst.Type())
	if err != nil {
		return err
	}
	for _, item := range items {
		name, ok := item.key.(string)
		if !ok {
			continue
		}
		i, ok := slices.BinarySearchFunc(fields, name, func(f field, key string) int {
			return strings.Compare(f.name, key)
		})
		if ok {
			if err := a.assign(dst.FieldByIndex(fields[i].index), item.value, depth+1); err != nil {
				return fmt.Errorf("msgpack: field %q: %w", name, err)
			}
		}
	}
	return nil
}

func (a *assigner) assignMap(dst reflect.Value, items pairs, depth int) error {
	if err := a.Charge(len(items), dst.Type().Elem().Size()+dst.Type().Key().Size()); err != nil {
		return err
	}
	m := reflect.MakeMapWithSize(dst.Type(), len(items))
	for _, item := range items {
		key := reflect.New(dst.Type().Key()).Elem()
		if err := a.assign(key, item.key, depth+1); err != nil {
			return fmt.Errorf("msgpack: map key: %w", err)
		}
		if !key.Comparable() {
			return fmt.Errorf("msgpack: map key of type %T is not comparable", item.key)
		}
		value := reflect.New(dst.Type().Elem()).Elem()
		if err := a.assign(value, item.value, depth+1); err != nil {
			return fmt.Errorf("msgpack: map value: %w", err)
		}
		m.SetMapIndex(key, value)
	}
	dst.Set(m)
	return nil
}

func generic(x any) any {
	switch value := x.(type) {
	case []any:
		for i, item := range value {
			value[i] = generic(item)
		}
	case pairs:
		m := make(map[string]any, len(value))
		for _, item := range value {
			name, ok := item.key.(string)
			if !ok {
				return value
			}
			if _, exists := m[name]; exists {
				return value
			}
			m[name] = generic(item.value)
		}
		return m
	}
	return x
}
