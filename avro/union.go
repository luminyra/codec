package avro

import (
	"fmt"
	"reflect"

	"github.com/luminyra/codec"
)

// Union names the branch of a union explicitly.
//
// When encoding, a Union in place of a union value selects the branch named
// by Type and encodes Value with it, so callers can choose between branches
// that would both hold the value. Without a Union, encoding picks the first
// branch in this order: null for nil, a branch of the value's own Go type,
// then any branch that holds the value without loss. An explicit Union
// therefore takes priority over the value's own type, which takes priority
// over a lossless branch. A Type that names no branch returns an error
// matching [codec.ErrUnsupportedType].
//
// When decoding into a Union, Type receives the name of the branch that the
// reader schema resolved, and Value its datum as decoding into an interface
// yields it. A *Union is nil for the null branch.
type Union struct {
	// Type names the branch: the full or unqualified name of a record, enum
	// or fixed, or the Avro type name of any other branch, such as "null",
	// "long", "string", "array" or "map". A logical type uses the name of
	// its underlying type.
	Type string
	// Value is the datum of the branch.
	Value any
}

var (
	unionType    = reflect.TypeFor[Union]()
	unionPtrType = reflect.TypeFor[*Union]()
)

// branchName returns the name that identifies schema s among the branches of
// a union, where unnamed types appear at most once.
func branchName(s *schema) string {
	return s.display()
}

// pick returns the index of the branch of s that name selects. A full name or
// type name wins over an unqualified name, which must be unambiguous.
func pick(s *schema, name string) (int, error) {
	short := -1
	for i, b := range s.branches {
		if branchName(b) == name {
			return i, nil
		}
		if b.name != "" && shortName(b.name) == name {
			if short >= 0 {
				return 0, fmt.Errorf("avro: union branch %q is ambiguous: %w", name, codec.ErrUnsupportedType)
			}
			short = i
		}
	}
	if short < 0 {
		return 0, fmt.Errorf("avro: union has no branch %q: %w", name, codec.ErrUnsupportedType)
	}
	return short, nil
}

// explicit encodes a Union value with the branch it names. For a schema that
// is not a union, the name must match the schema itself. Depth grows with each Union, so a Union that holds itself ends with an
// error.
func (e *encoder) explicit(s *schema, u reflect.Value, depth int) error {
	name, value := u.Field(0).String(), u.Field(1)
	if s.kind != kindUnion {
		if branchName(s) != name && (s.name == "" || shortName(s.name) != name) {
			return fmt.Errorf("avro: cannot encode union branch %q as %s: %w", name, s.display(), codec.ErrUnsupportedType)
		}
		return e.encode(s, value, depth+1)
	}
	i, err := pick(s, name)
	if err != nil {
		return err
	}
	e.long(int64(i))
	return e.encode(s.branches[i], value, depth+1)
}

// assignUnion stores generic value v of reader schema s in dst, a Union or a
// *Union, with the name of the branch it holds.
func assignUnion(s *schema, v any, dst reflect.Value) {
	if u, ok := v.(unionValue); ok {
		s, v = s.branches[u.index], u.value
	}
	if dst.Kind() == reflect.Pointer {
		if s.kind == kindNull {
			dst.SetZero()
			return
		}
		if dst.IsNil() {
			dst.Set(reflect.New(unionType))
		}
		dst = dst.Elem()
	}
	dst.Set(reflect.ValueOf(Union{Type: branchName(s), Value: natural(s, v)}))
}
