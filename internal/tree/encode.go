package tree

import (
	"encoding"
	"errors"
	"fmt"
	"reflect"
	"slices"
	"time"
	"unicode/utf8"

	"github.com/luminyra/codec"
	"github.com/luminyra/codec/internal/limit"
)

// Encode builds a document using the field names accepted by Decode.
// The resulting maps have sorted keys. TOML retains native date-times.
// Maps, lists and structs nested deeper than [limit.MaxDepth] are an error.
func Encode(v any, tag string) (*Node, error) {
	e := encoder{tag: tag, active: make(map[visit]bool)}
	return e.node(reflect.ValueOf(v), 0)
}

type encoder struct {
	tag    string
	active map[visit]bool // references on the current path
}

type visit struct {
	typ reflect.Type
	ptr uintptr
	len int // slices can share a first element and have different lengths
}

var textMarshalerType = reflect.TypeFor[encoding.TextMarshaler]()

// node encodes v. Depth counts the enclosing maps, lists and structs.
func (e *encoder) node(v reflect.Value, depth int) (*Node, error) {
	if depth > limit.MaxDepth {
		return nil, fmt.Errorf("nesting exceeds %d levels", limit.MaxDepth)
	}
	for v.Kind() == reflect.Interface {
		v = v.Elem()
	}
	if !v.IsValid() {
		return &Node{Kind: Null}, nil
	}
	switch v.Kind() {
	case reflect.Pointer, reflect.Map, reflect.Slice:
		if v.IsNil() {
			return &Node{Kind: Null}, nil
		}
		ref := visit{typ: v.Type(), ptr: v.Pointer()}
		if v.Kind() == reflect.Slice {
			ref.len = v.Len()
		}
		if e.active[ref] {
			return nil, fmt.Errorf("cycle through %s", v.Type())
		}
		e.active[ref] = true
		defer delete(e.active, ref)
	}
	if v.Kind() == reflect.Pointer {
		return e.node(v.Elem(), depth)
	}
	t := v.Type()
	var value any
	switch {
	case t == timeType:
		tm := v.Interface().(time.Time)
		if _, offset := tm.Zone(); offset%60 != 0 {
			return nil, errors.New("date-time UTC offset must be a whole number of minutes")
		}
		if e.tag == "toml" {
			value = tm
		} else {
			b, err := tm.MarshalText()
			if err != nil {
				return nil, err
			}
			value = string(b)
		}
	case t == durationType:
		value = time.Duration(v.Int()).String()
	case t.Implements(textMarshalerType) || reflect.PointerTo(t).Implements(textMarshalerType):
		if !t.Implements(textMarshalerType) {
			// Map entries and non-pointer arguments may be unaddressable.
			if v.CanAddr() {
				v = v.Addr()
			} else {
				ptr := reflect.New(t)
				ptr.Elem().Set(v)
				v = ptr
			}
		}
		b, err := v.Interface().(encoding.TextMarshaler).MarshalText()
		if err != nil {
			return nil, fmt.Errorf("marshal %s: %w", t, err)
		}
		value = string(b)
	case t == bytesType:
		value = string(v.Bytes())
	default:
		switch v.Kind() {
		case reflect.Bool:
			value = v.Bool()
		case reflect.String:
			value = v.String()
		case reflect.Int, reflect.Int8, reflect.Int16, reflect.Int32, reflect.Int64:
			value = v.Int()
		case reflect.Uint, reflect.Uint8, reflect.Uint16, reflect.Uint32, reflect.Uint64:
			value = v.Uint()
		case reflect.Float32, reflect.Float64:
			value = v.Float()
		case reflect.Array, reflect.Slice:
			n := &Node{Kind: List, Items: make([]*Node, v.Len())}
			for i := range v.Len() {
				item, err := e.node(v.Index(i), depth+1)
				if err != nil {
					return nil, fmt.Errorf("[%d]: %w", i, err)
				}
				n.Items[i] = item
			}
			return n, nil
		case reflect.Map, reflect.Struct:
			return e.mapping(v, depth)
		default:
			return nil, fmt.Errorf("%w %s", codec.ErrUnsupportedType, t)
		}
	}
	s, quoted := value.(string)
	if quoted && !utf8.ValidString(s) {
		return nil, errors.New("text is not valid UTF-8")
	}
	return &Node{Kind: Scalar, Value: value, Quoted: quoted}, nil
}

func (e *encoder) mapping(v reflect.Value, depth int) (*Node, error) {
	n := NewMap(0)
	t := v.Type()
	if v.Kind() == reflect.Map {
		if t.Key().Kind() != reflect.String {
			return nil, fmt.Errorf("map keys must be strings, got %s: %w", t.Key(), codec.ErrUnsupportedType)
		}
		for it := v.MapRange(); it.Next(); {
			if err := e.field(n, it.Key().String(), it.Value(), depth); err != nil {
				return nil, err
			}
		}
	} else {
		fields := fieldsOf(t, e.tag)
		if len(fields.ByName) == 0 && fields.Private && !fields.Ignored {
			return nil, fmt.Errorf("%s has no exported fields: %w", t, codec.ErrUnsupportedType)
		}
		for name, field := range fields.ByName {
			if field.Ambiguous {
				return nil, fmt.Errorf("%s has conflicting fields for %q: %w", t, name, codec.ErrUnsupportedType)
			}
			fv := v.FieldByIndex(field.Index)
			if field.Has("omitempty") && empty(fv) {
				continue
			}
			if err := e.field(n, name, fv, depth); err != nil {
				return nil, err
			}
		}
	}
	slices.Sort(n.Keys)
	return n, nil
}

func (e *encoder) field(n *Node, key string, v reflect.Value, depth int) error {
	if !utf8.ValidString(key) {
		return fmt.Errorf("key %q is not valid UTF-8", key)
	}
	child, err := e.node(v, depth+1)
	if err != nil {
		return fmt.Errorf("%q: %w", key, err)
	}
	n.Set(key, child)
	return nil
}

// empty reports whether the omitempty field option suppresses v.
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
