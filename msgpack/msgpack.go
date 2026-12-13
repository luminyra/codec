// Package msgpack encodes and decodes MessagePack data.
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
)

// Codec encodes MessagePack data with the application/vnd.msgpack content type.
var Codec = format.New("application/vnd.msgpack", Marshal, Unmarshal)

// Marshal encodes v as one MessagePack value. Struct fields use their Go
// names or msgpack tags, with "-" and ",omitempty" supported. A time.Time is a
// timestamp, a time.Duration is an int64 nanosecond count, and byte slices
// and values implementing encoding.BinaryMarshaler use the binary format.
// For a user extension, pass an anonymous struct{ Type int8; Data []byte }.
func Marshal(v any) ([]byte, error) {
	var out output
	if err := out.value(reflect.ValueOf(v), 0); err != nil {
		return nil, err
	}
	return out, nil
}

func (out *output) value(v reflect.Value, depth int) error {
	if depth > maxDepth {
		return errors.New("msgpack: nesting limit exceeded or cyclic value")
	}
	for v.Kind() == reflect.Interface {
		v = v.Elem()
	}
	if !v.IsValid() {
		*out = append(*out, 0xc0)
		return nil
	}
	switch v.Kind() {
	case reflect.Pointer, reflect.Map, reflect.Slice:
		if v.IsNil() {
			*out = append(*out, 0xc0)
			return nil
		}
	}
	if v.Kind() == reflect.Pointer {
		return out.value(v.Elem(), depth+1)
	}
	switch x := v.Interface().(type) {
	case time.Time:
		out.timestamp(x)
		return nil
	case time.Duration:
		out.number(0xd3, 8, uint64(x))
		return nil
	case extension:
		if x.Type == -1 {
			return errors.New("msgpack: extension type -1 is reserved for time.Time")
		}
		return out.ext(x.Type, x.Data)
	case pairs:
		if err := out.header(len(x), 0x80, 16, 0xde); err != nil {
			return err
		}
		for _, item := range x {
			if err := out.value(reflect.ValueOf(item.key), depth+1); err != nil {
				return err
			}
			if err := out.value(reflect.ValueOf(item.value), depth+1); err != nil {
				return err
			}
		}
		return nil
	}
	if reflect.PointerTo(v.Type()).Implements(reflect.TypeFor[encoding.BinaryMarshaler]()) {
		var ptr reflect.Value
		if v.CanAddr() {
			ptr = v.Addr()
		} else {
			ptr = reflect.New(v.Type())
			ptr.Elem().Set(v)
		}
		data, err := ptr.Interface().(encoding.BinaryMarshaler).MarshalBinary()
		if err != nil {
			return fmt.Errorf("msgpack: marshal %s: %w", v.Type(), err)
		}
		return out.binary(data)
	}
	switch v.Kind() {
	case reflect.Bool:
		if v.Bool() {
			*out = append(*out, 0xc3)
		} else {
			*out = append(*out, 0xc2)
		}
	case reflect.String:
		return out.string(v.String())
	case reflect.Int, reflect.Int8, reflect.Int16, reflect.Int32, reflect.Int64:
		out.signed(v.Int())
	case reflect.Uint, reflect.Uint8, reflect.Uint16, reflect.Uint32, reflect.Uint64, reflect.Uintptr:
		out.unsigned(v.Uint())
	case reflect.Float32:
		out.number(0xca, 4, uint64(math.Float32bits(float32(v.Float()))))
	case reflect.Float64:
		out.number(0xcb, 8, math.Float64bits(v.Float()))
	case reflect.Array, reflect.Slice:
		if v.Kind() == reflect.Slice && v.Type().Elem().Kind() == reflect.Uint8 {
			return out.binary(v.Bytes())
		}
		if err := out.header(v.Len(), 0x90, 16, 0xdc); err != nil {
			return err
		}
		for i := range v.Len() {
			if err := out.value(v.Index(i), depth+1); err != nil {
				return fmt.Errorf("msgpack: index %d: %w", i, err)
			}
		}
	case reflect.Map:
		if err := out.header(v.Len(), 0x80, 16, 0xde); err != nil {
			return err
		}
		for it := v.MapRange(); it.Next(); {
			if err := out.value(it.Key(), depth+1); err != nil {
				return err
			}
			if err := out.value(it.Value(), depth+1); err != nil {
				return err
			}
		}
	case reflect.Struct:
		fields, err := fieldsOf(v.Type())
		if err != nil {
			return err
		}
		fields = slices.DeleteFunc(fields, func(f field) bool {
			return f.omitEmpty && empty(v.FieldByIndex(f.index))
		})
		if err := out.header(len(fields), 0x80, 16, 0xde); err != nil {
			return err
		}
		for _, f := range fields {
			if err := out.string(f.name); err != nil {
				return err
			}
			if err := out.value(v.FieldByIndex(f.index), depth+1); err != nil {
				return fmt.Errorf("msgpack: field %q: %w", f.name, err)
			}
		}
	default:
		return fmt.Errorf("msgpack: cannot encode %s: %w", v.Type(), codec.ErrUnsupportedType)
	}
	return nil
}

func (out *output) string(s string) error {
	if err := out.header(len(s), 0xa0, 32, 0xda); err != nil {
		return err
	}
	*out = append(*out, s...)
	return nil
}

func (out *output) binary(p []byte) error {
	if err := out.header(len(p), 0, 0, 0xc5); err != nil {
		return err
	}
	*out = append(*out, p...)
	return nil
}

type field struct {
	name      string
	index     []int
	omitEmpty bool
}

// An untagged embedded struct promotes its fields. As with the configuration
// codecs, a direct field shadows a deeper field of the same serialized name.
func fieldsOf(t reflect.Type) ([]field, error) {
	var fields []field
	var walk func(reflect.Type, []int)
	walk = func(t reflect.Type, index []int) {
		for f := range t.Fields() {
			name, opts, _ := strings.Cut(f.Tag.Get("msgpack"), ",")
			if name == "-" {
				continue
			}
			path := append(index[:len(index):len(index)], f.Index...)
			if f.Anonymous && name == "" && f.Type.Kind() == reflect.Struct &&
				f.Type != reflect.TypeFor[time.Time]() && !reflect.PointerTo(f.Type).Implements(reflect.TypeFor[encoding.BinaryMarshaler]()) {
				walk(f.Type, path)
				continue
			}
			if !f.IsExported() {
				continue
			}
			if name == "" {
				name = f.Name
			}
			fields = append(fields, field{name, path, slices.Contains(strings.Split(opts, ","), "omitempty")})
		}
	}
	walk(t, nil)
	slices.SortStableFunc(fields, func(a, b field) int {
		if a.name != b.name {
			return strings.Compare(a.name, b.name)
		}
		return len(a.index) - len(b.index)
	})
	visible := fields[:0]
	for len(fields) != 0 {
		one := fields[0]
		fields = fields[1:]
		if len(fields) > 0 && fields[0].name == one.name && len(fields[0].index) == len(one.index) {
			return nil, fmt.Errorf("msgpack: conflicting fields for %q in %s: %w", one.name, t, codec.ErrUnsupportedType)
		}
		visible = append(visible, one)
		for len(fields) > 0 && fields[0].name == one.name {
			fields = fields[1:]
		}
	}
	return visible, nil
}

func empty(v reflect.Value) bool {
	switch v.Kind() {
	case reflect.Array, reflect.Map, reflect.Slice, reflect.String:
		return v.Len() == 0
	case reflect.Struct:
		return false
	default:
		return v.IsZero()
	}
}
