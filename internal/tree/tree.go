// Package tree maps TOML and YAML document trees to and from Go values.
package tree

import (
	"errors"
	"fmt"
	"reflect"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/luminyra/codec"
	"github.com/luminyra/codec/internal/fields"
	"github.com/luminyra/codec/internal/limit"
)

// Kind is the kind of a [Node].
type Kind uint8

// The kinds of node.
const (
	Null Kind = iota
	Scalar
	Map
	List
)

// Node is a value parsed from a document.
type Node struct {
	Kind Kind
	Line int // line of the value in the document, from 1

	// Value holds a string, number, bool or date-time. The TOML parser uses
	// [Time] to distinguish local and offset date-times. Quoted marks a
	// string that must stay a string: a TOML string
	// or a quoted YAML scalar. Any other string is a plain YAML scalar,
	// parsed according to the type it is stored in.
	Value  any
	Quoted bool

	Keys   []string         // a map's keys, in document order
	Fields map[string]*Node // a map's values
	Items  []*Node          // a list's items
}

// NewMap returns an empty map node.
func NewMap(line int) *Node {
	return &Node{Kind: Map, Line: line, Fields: map[string]*Node{}}
}

// Set adds key to the map n.
func (n *Node) Set(key string, v *Node) {
	n.Keys = append(n.Keys, key)
	n.Fields[key] = v
}

// Time is a TOML date, time or date-time. Local ones, without an offset,
// are in time.Local.
type Time struct {
	Time        time.Time
	Local       bool
	Text        string // as written in the document
	Nonexistent bool   // time.Local skips this civil time during an offset transition
}

// Decode stores root in the value v points to.
//
// A map is stored in a struct, matching keys to the fields named by the tag
// with the given name, or by their Go names, exactly. A key that matches no
// field is an error. Only the fields the document mentions are set, so the
// struct keeps its other values; maps are merged and lists are replaced. A
// null sets the zero value. A scalar is parsed by the rules of parseText;
// plain resolves a plain scalar stored in an any.
//
// Decode reports every problem it finds, each with its line and key path. The
// messages never quote a value: it may be a password that lacks its quotes.
// Only an error of a type's own UnmarshalText is passed on as it is.
// Maps and lists nested deeper than [limit.MaxDepth] are an error. The typed
// slices, arrays, maps and pointers it allocates share a [limit.Budget]
// scaled from input, the size of the document in bytes, so a short document
// cannot fill a wide element type thousands of times over; going past it is
// an error that matches [limit.ErrExceeded] and ends the decode.
func Decode(root *Node, v any, tag string, plain func(string) (any, error), input int) error {
	rv := reflect.ValueOf(v)
	if rv.Kind() != reflect.Pointer || rv.IsNil() {
		return fmt.Errorf("cannot decode into %T: need a non-nil pointer: %w", v, codec.ErrUnsupportedType)
	}
	d := &decoder{tag: tag, plain: plain, budget: limit.Destination(input, 0)}
	d.decode(root, rv.Elem(), 0)
	return errors.Join(d.errs...)
}

// segment is one step of the key path to the node being decoded.
type segment struct {
	key   string
	index int // the list index, or -1 for a map key
}

type decoder struct {
	tag   string
	plain func(string) (any, error)
	errs  []error
	// path leads to the current node. It is rendered only when an error
	// names it, so decoding does not build a string for every node.
	path []segment
	// budget bounds the typed allocations; exceeded stops the decode once
	// it runs out.
	budget   limit.Budget
	exceeded bool
}

// charge takes count values of type t from the budget, recording the error
// and reporting false when they do not fit.
func (d *decoder) charge(n *Node, count int, t reflect.Type) bool {
	if err := d.budget.Charge(count, t.Size()); err != nil {
		d.fail(n, "%w", err)
		d.exceeded = true
		return false
	}
	return true
}

func (d *decoder) pathString() string {
	var b strings.Builder
	for _, s := range d.path {
		switch {
		case s.index >= 0:
			b.WriteByte('[')
			b.WriteString(strconv.Itoa(s.index))
			b.WriteByte(']')
		case b.Len() > 0:
			b.WriteByte('.')
			fallthrough
		default:
			b.WriteString(s.key)
		}
	}
	return b.String()
}

// fail records an error at n. The format may wrap an error with %w.
func (d *decoder) fail(n *Node, format string, args ...any) {
	err := fmt.Errorf(format, args...)
	if s := d.pathString(); s != "" {
		err = fmt.Errorf("%s: %w", s, err)
	}
	d.errs = append(d.errs, fmt.Errorf("line %d: %w", n.Line, err))
}

// decode stores n in v. Depth counts the enclosing maps and lists, and
// pointers to pointers, which a self-referential type such as type P *P
// would otherwise follow without end.
func (d *decoder) decode(n *Node, v reflect.Value, depth int) {
	t := v.Type()
	if d.exceeded {
		return
	}
	if depth > limit.MaxDepth {
		d.fail(n, "nesting exceeds %d levels", limit.MaxDepth)
		return
	}
	switch {
	case n.Kind == Null:
		v.SetZero()
	case t.Kind() == reflect.Interface && t.NumMethod() == 0:
		// An earlier configuration source may have populated this mapping.
		// Apply the same merge as a field with a declared map type.
		if prev := v.Elem(); n.Kind == Map && prev.Kind() == reflect.Map && prev.Type().Key().Kind() == reflect.String {
			m := reflect.New(prev.Type()).Elem()
			m.Set(prev)
			d.decode(n, m, depth)
			v.Set(m)
			return
		}
		before := len(d.errs)
		value := d.generic(n, depth)
		if len(d.errs) == before {
			v.Set(reflect.ValueOf(value))
		}
	case t.Kind() == reflect.Pointer:
		if v.IsNil() {
			if !d.charge(n, 1, t.Elem()) {
				return
			}
			v.Set(reflect.New(t.Elem()))
		}
		if t.Elem().Kind() == reflect.Pointer {
			depth++
		}
		d.decode(n, v.Elem(), depth)
	case t == timeType && n.Kind == Scalar:
		if tt, ok := n.Value.(Time); ok {
			if tt.Nonexistent {
				d.fail(n, "local date/time does not exist in %s", time.Local)
				return
			}
			v.Set(reflect.ValueOf(tt.Time))
			return
		}
		d.decodeScalar(n, v)
	case scalar(t):
		d.decodeScalar(n, v)
	case t.Kind() == reflect.Slice || t.Kind() == reflect.Array:
		if n.Kind != List {
			d.fail(n, "want a list for %s", t)
			return
		}
		var out reflect.Value
		if t.Kind() == reflect.Array {
			if len(n.Items) != t.Len() {
				d.fail(n, "want %d items for %s, got %d", t.Len(), t, len(n.Items))
				return
			}
			if !d.charge(n, 1, t) {
				return
			}
			out = reflect.New(t).Elem()
		} else {
			if !d.charge(n, len(n.Items), t.Elem()) {
				return
			}
			out = reflect.MakeSlice(t, len(n.Items), len(n.Items))
		}
		for i, item := range n.Items {
			d.path = append(d.path, segment{index: i})
			d.decode(item, out.Index(i), depth+1)
			d.path = d.path[:len(d.path)-1]
		}
		v.Set(out)
	case t.Kind() == reflect.Map && t.Key().Kind() == reflect.String:
		if n.Kind != Map {
			d.fail(n, "want a table for %s", t)
			return
		}
		if !d.charge(n, len(n.Keys), t.Key()) || !d.charge(n, len(n.Keys), t.Elem()) {
			return
		}
		if v.IsNil() {
			v.Set(reflect.MakeMapWithSize(t, len(n.Keys)))
		}
		for _, key := range n.Keys {
			k := reflect.ValueOf(key).Convert(t.Key())
			elem := reflect.New(t.Elem()).Elem()
			if old := v.MapIndex(k); old.IsValid() {
				elem.Set(old)
			}
			d.path = append(d.path, segment{key, -1})
			d.decode(n.Fields[key], elem, depth+1)
			d.path = d.path[:len(d.path)-1]
			v.SetMapIndex(k, elem)
		}
	case t.Kind() == reflect.Struct:
		if n.Kind != Map {
			d.fail(n, "want a table for %s", t)
			return
		}
		fields := fieldsOf(t, d.tag)
		for _, key := range n.Keys {
			field, ok := fields.ByName[key]
			if !ok {
				d.fail(n.Fields[key], "unknown key %q", key)
				continue
			}
			d.path = append(d.path, segment{key, -1})
			d.decode(n.Fields[key], v.FieldByIndex(field.Index), depth+1)
			d.path = d.path[:len(d.path)-1]
		}
	default:
		d.fail(n, "%w %s", codec.ErrUnsupportedType, t)
	}
}

// decodeScalar stores a scalar node in v, whose type is scalar.
func (d *decoder) decodeScalar(n *Node, v reflect.Value) {
	t := v.Type()
	if n.Kind != Scalar {
		d.fail(n, "want a single value for %s", t)
		return
	}
	if s, ok := n.Value.(string); ok {
		if n.Quoted && !stringLike(t) {
			d.fail(n, "cannot use a quoted string as %s", t)
		} else if err := parseText(v, s); err != nil {
			d.fail(n, "%v", err)
		}
		return
	}
	if stringLike(t) {
		hint := "; put the value in quotes"
		if t == durationType {
			hint = `; write durations as strings such as "30s"`
		}
		d.fail(n, "cannot use %s as %s%s", describe(n.Value), t, hint)
		return
	}
	if setTyped(v, n.Value) {
		return
	}
	switch n.Value.(type) {
	case int64:
		if v.CanFloat() {
			d.fail(n, "integer cannot be represented exactly as %s", t)
			return
		}
		if isNumber(t) {
			d.fail(n, "integer out of range for %s", t)
			return
		}
	case float64:
		if t.Kind() == reflect.Float32 {
			d.fail(n, "float out of range for float32")
			return
		}
	}
	d.fail(n, "cannot use %s as %s", describe(n.Value), t)
}

// setTyped stores a TOML bool, integer or float in v, and reports whether
// its type and range fit.
func setTyped(v reflect.Value, x any) bool {
	switch x := x.(type) {
	case bool:
		if v.Kind() == reflect.Bool {
			v.SetBool(x)
			return true
		}
	case int64:
		switch {
		case v.CanInt() && !v.OverflowInt(x):
			v.SetInt(x)
			return true
		case v.CanUint() && x >= 0 && !v.OverflowUint(uint64(x)):
			v.SetUint(uint64(x))
			return true
		case v.CanFloat():
			f := float64(x)
			if v.Kind() == reflect.Float32 {
				f = float64(float32(x))
			}
			if f >= 0x1p63 || int64(f) != x {
				return false
			}
			v.SetFloat(f)
			return true
		}
	case float64:
		if v.CanFloat() && !v.OverflowFloat(x) && (v.Kind() == reflect.Float64 || x == 0 || float32(x) != 0) {
			v.SetFloat(x)
			return true
		}
	}
	return false
}

// describe names the kind of a TOML value that is not a string, never the
// value.
func describe(v any) string {
	switch v.(type) {
	case bool:
		return "a bool"
	case int64:
		return "an integer"
	case float64:
		return "a float"
	}
	return "a date or time"
}

// generic returns n as an any holds it: a map[string]any, an []any, nil or
// a scalar. An offset date-time is a time.Time, and a local one its text.
func (d *decoder) generic(n *Node, depth int) any {
	if depth > limit.MaxDepth {
		d.fail(n, "nesting exceeds %d levels", limit.MaxDepth)
		return nil
	}
	switch n.Kind {
	case Map:
		m := make(map[string]any, len(n.Keys))
		for _, k := range n.Keys {
			d.path = append(d.path, segment{k, -1})
			m[k] = d.generic(n.Fields[k], depth+1)
			d.path = d.path[:len(d.path)-1]
		}
		return m
	case List:
		s := make([]any, len(n.Items))
		for i, item := range n.Items {
			d.path = append(d.path, segment{index: i})
			s[i] = d.generic(item, depth+1)
			d.path = d.path[:len(d.path)-1]
		}
		return s
	case Null:
		return nil
	}
	switch x := n.Value.(type) {
	case string:
		if !n.Quoted && d.plain != nil {
			value, err := d.plain(x)
			if err != nil {
				d.fail(n, "%v", err)
			}
			return value
		}
	case Time:
		if x.Local {
			return x.Text
		}
		return x.Time
	}
	return n.Value
}

// specs holds the field rules of each tag key. An untagged embedded struct
// promotes its fields unless it reads itself from text.
var specs sync.Map // string -> *fields.Spec

func fieldsOf(t reflect.Type, tag string) *fields.Set {
	spec, ok := specs.Load(tag)
	if !ok {
		spec, _ = specs.LoadOrStore(tag, &fields.Spec{Tag: tag, Promote: func(t reflect.Type) bool { return !textual(t) }})
	}
	return fields.Of(t, spec.(*fields.Spec))
}
