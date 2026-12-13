// Package tree maps TOML and YAML document trees to and from Go values.
package tree

import (
	"errors"
	"fmt"
	"reflect"
	"strings"
	"time"

	"github.com/luminyra/codec"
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
// Decode reports every problem it finds, each with its line and key path.
func Decode(root *Node, v any, tag string, plain func(string) (any, error)) error {
	rv := reflect.ValueOf(v)
	if rv.Kind() != reflect.Pointer || rv.IsNil() {
		return fmt.Errorf("cannot decode into %T: need a non-nil pointer: %w", v, codec.ErrUnsupportedType)
	}
	d := &decoder{tag: tag, plain: plain}
	d.decode(root, rv.Elem(), "")
	return errors.Join(d.errs...)
}

type decoder struct {
	tag   string
	plain func(string) (any, error)
	errs  []error
}

func (d *decoder) fail(n *Node, path, format string, args ...any) {
	err := fmt.Errorf(format, args...)
	if path != "" {
		err = fmt.Errorf("%s: %w", path, err)
	}
	d.errs = append(d.errs, fmt.Errorf("line %d: %w", n.Line, err))
}

func (d *decoder) decode(n *Node, v reflect.Value, path string) {
	t := v.Type()
	switch {
	case n.Kind == Null:
		v.SetZero()
	case t.Kind() == reflect.Interface && t.NumMethod() == 0:
		// An earlier configuration source may have populated this mapping.
		// Apply the same merge as a field with a declared map type.
		if prev := v.Elem(); n.Kind == Map && prev.Kind() == reflect.Map && prev.Type().Key().Kind() == reflect.String {
			m := reflect.New(prev.Type()).Elem()
			m.Set(prev)
			d.decode(n, m, path)
			v.Set(m)
			return
		}
		before := len(d.errs)
		value := d.generic(n, path)
		if len(d.errs) == before {
			v.Set(reflect.ValueOf(value))
		}
	case t.Kind() == reflect.Pointer:
		if v.IsNil() {
			v.Set(reflect.New(t.Elem()))
		}
		d.decode(n, v.Elem(), path)
	case t == timeType && n.Kind == Scalar:
		if tt, ok := n.Value.(Time); ok {
			if tt.Nonexistent {
				d.fail(n, path, "local date/time %q does not exist in %s", tt.Text, time.Local)
				return
			}
			v.Set(reflect.ValueOf(tt.Time))
			return
		}
		d.decodeScalar(n, v, path)
	case scalar(t):
		d.decodeScalar(n, v, path)
	case t.Kind() == reflect.Slice || t.Kind() == reflect.Array:
		if n.Kind != List {
			d.fail(n, path, "want a list for %s", t)
			return
		}
		var out reflect.Value
		if t.Kind() == reflect.Array {
			if len(n.Items) != t.Len() {
				d.fail(n, path, "want %d items for %s, got %d", t.Len(), t, len(n.Items))
				return
			}
			out = reflect.New(t).Elem()
		} else {
			out = reflect.MakeSlice(t, len(n.Items), len(n.Items))
		}
		for i, item := range n.Items {
			d.decode(item, out.Index(i), fmt.Sprintf("%s[%d]", path, i))
		}
		v.Set(out)
	case t.Kind() == reflect.Map && t.Key().Kind() == reflect.String:
		if n.Kind != Map {
			d.fail(n, path, "want a table for %s", t)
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
			d.decode(n.Fields[key], elem, join(path, key))
			v.SetMapIndex(k, elem)
		}
	case t.Kind() == reflect.Struct:
		if n.Kind != Map {
			d.fail(n, path, "want a table for %s", t)
			return
		}
		fields := fieldNames(t, d.tag)
		for _, key := range n.Keys {
			field, ok := fields.byName[key]
			if !ok {
				d.fail(n.Fields[key], path, "unknown key %q", key)
				continue
			}
			d.decode(n.Fields[key], v.FieldByIndex(field.index), join(path, key))
		}
	default:
		d.fail(n, path, "%w %s", codec.ErrUnsupportedType, t)
	}
}

// decodeScalar stores a scalar node in v, whose type is scalar.
func (d *decoder) decodeScalar(n *Node, v reflect.Value, path string) {
	t := v.Type()
	if n.Kind != Scalar {
		d.fail(n, path, "want a single value for %s", t)
		return
	}
	if s, ok := n.Value.(string); ok {
		if n.Quoted && !stringLike(t) {
			d.fail(n, path, "cannot use the string %q as %s", s, t)
		} else if err := parseText(v, s); err != nil {
			d.fail(n, path, "%v", err)
		}
		return
	}
	if stringLike(t) {
		hint := ""
		if t == durationType {
			hint = `; write durations as strings such as "30s"`
		}
		d.fail(n, path, "cannot use %s as %s%s", describe(n.Value), t, hint)
		return
	}
	if setTyped(v, n.Value) {
		return
	}
	switch x := n.Value.(type) {
	case int64:
		if v.CanFloat() {
			d.fail(n, path, "integer %d cannot be represented exactly as %s", x, t)
			return
		}
		if isNumber(t) {
			d.fail(n, path, "value %d out of range for %s", x, t)
			return
		}
	case float64:
		if t.Kind() == reflect.Float32 {
			d.fail(n, path, "value %v out of range for float32", x)
			return
		}
	}
	d.fail(n, path, "cannot use %s as %s", describe(n.Value), t)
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

func describe(v any) string {
	switch x := v.(type) {
	case bool:
		return fmt.Sprintf("the bool %t", x)
	case int64:
		return fmt.Sprintf("the integer %d", x)
	case float64:
		return fmt.Sprintf("the float %v", x)
	case Time:
		return "the date-time " + x.Text
	}
	return fmt.Sprintf("%v", v)
}

// generic returns n as an any holds it: a map[string]any, an []any, nil or
// a scalar. An offset date-time is a time.Time, and a local one its text.
func (d *decoder) generic(n *Node, path string) any {
	switch n.Kind {
	case Map:
		m := make(map[string]any, len(n.Keys))
		for _, k := range n.Keys {
			m[k] = d.generic(n.Fields[k], join(path, k))
		}
		return m
	case List:
		s := make([]any, len(n.Items))
		for i, item := range n.Items {
			s[i] = d.generic(item, fmt.Sprintf("%s[%d]", path, i))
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
				d.fail(n, path, "%v", err)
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

func join(path, key string) string {
	if path == "" {
		return key
	}
	return path + "." + key
}

type fieldMatch struct {
	index     []int // The field selected by Decode.
	ambiguous bool  // Multiple fields share the shallowest depth.
}

type structFields struct {
	byName  map[string]fieldMatch
	private bool // Contains private fields, including in promoted structs.
	ignored bool // At least one field explicitly opted out of this format.
}

// fieldNames applies the tag and embedding rules for both directions.
// Decode resolves equal-depth matches as before. Encode needs to know that
// a second field would be lost if it wrote only the selected one.
func fieldNames(t reflect.Type, tag string) structFields {
	fields := structFields{byName: make(map[string]fieldMatch)}
	var embedded []reflect.StructField
	for sf := range t.Fields() {
		name, _, _ := strings.Cut(sf.Tag.Get(tag), ",")
		switch {
		case name == "-":
			fields.ignored = true
			continue
		case sf.Anonymous && name == "" && sf.Type.Kind() == reflect.Struct && !textual(sf.Type):
			embedded = append(embedded, sf)
			continue
		case !sf.IsExported():
			fields.private = true
			continue
		case name == "":
			name = sf.Name
		}
		_, duplicate := fields.byName[name]
		fields.byName[name] = fieldMatch{index: sf.Index, ambiguous: duplicate}
	}
	for _, sf := range embedded {
		promoted := fieldNames(sf.Type, tag)
		fields.private = fields.private || promoted.private
		fields.ignored = fields.ignored || promoted.ignored
		for name, field := range promoted.byName {
			old, ok := fields.byName[name]
			depth := len(field.index) + 1
			switch {
			case !ok || depth < len(old.index):
				field.index = append(sf.Index[:len(sf.Index):len(sf.Index)], field.index...)
				fields.byName[name] = field
			case depth == len(old.index):
				old.ambiguous = true
				fields.byName[name] = old
			}
		}
	}
	return fields
}
