// Package msgpack encodes and decodes MessagePack data.
package msgpack

import (
	"bytes"
	"encoding"
	"errors"
	"fmt"
	"math"
	"reflect"
	"slices"
	"sync"
	"time"

	"github.com/luminyra/codec"
	"github.com/luminyra/codec/internal/fields"
)

// Codec encodes MessagePack data with the application/vnd.msgpack content type.
var Codec = codec.New("application/vnd.msgpack", Marshal, Unmarshal)

// Marshal encodes v as one MessagePack value. Struct fields use their Go
// names or msgpack tags, with "-" and ",omitempty" supported. A time.Time is a
// timestamp, a time.Duration is an int64 nanosecond count, and byte slices
// and values implementing encoding.BinaryMarshaler use the binary format.
// For a user extension, pass an anonymous struct{ Type int8; Data []byte }.
// Map entries are sorted by their encoded keys, so equal values always
// encode to the same bytes.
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
		// Entries are written in the order of their encoded keys, so equal
		// maps encode to equal bytes.
		type entry struct {
			key   output
			value reflect.Value
		}
		entries := make([]entry, 0, v.Len())
		for it := v.MapRange(); it.Next(); {
			var key output
			if err := key.value(it.Key(), depth+1); err != nil {
				return err
			}
			entries = append(entries, entry{key, it.Value()})
		}
		slices.SortFunc(entries, func(a, b entry) int { return bytes.Compare(a.key, b.key) })
		for _, e := range entries {
			*out = append(*out, e.key...)
			if err := out.value(e.value, depth+1); err != nil {
				return err
			}
		}
	case reflect.Struct:
		fields, err := fieldsOf(v.Type())
		if err != nil {
			return err
		}
		if slices.ContainsFunc(fields, func(f field) bool { return f.omitEmpty }) {
			// The cached field list is shared, so omit fields from a copy.
			fields = slices.DeleteFunc(slices.Clone(fields), func(f field) bool {
				return f.omitEmpty && empty(v.FieldByIndex(f.index))
			})
		}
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

// structFields caches the fields of each struct type, or the error that
// describes its conflicting fields.
var structFields sync.Map // reflect.Type -> fieldSet

type fieldSet struct {
	fields []field
	err    error
}

// spec promotes the fields of an untagged embedded struct unless it has its
// own encoding, as a time.Time or a binary marshaler does.
var spec = fields.Spec{Tag: "msgpack", Promote: func(t reflect.Type) bool {
	return t != reflect.TypeFor[time.Time]() && !reflect.PointerTo(t).Implements(reflect.TypeFor[encoding.BinaryMarshaler]())
}}

// fieldsOf returns the serialized fields of a struct type, sorted by name.
// An untagged embedded struct promotes its fields. As with the configuration
// codecs, a direct field shadows a deeper field of the same serialized name,
// and two fields that tie at the shallowest depth are an error.
func fieldsOf(t reflect.Type) ([]field, error) {
	if cached, ok := structFields.Load(t); ok {
		set := cached.(fieldSet)
		return set.fields, set.err
	}
	var set fieldSet
	for _, f := range fields.Of(t, &spec).Sorted {
		if f.Ambiguous {
			set = fieldSet{err: fmt.Errorf("msgpack: conflicting fields for %q in %s: %w", f.Name, t, codec.ErrUnsupportedType)}
			break
		}
		set.fields = append(set.fields, field{f.Name, f.Index, f.Has("omitempty")})
	}
	structFields.Store(t, set)
	return set.fields, set.err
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
