package avro

import (
	"fmt"
	"math"
	"math/big"
	"reflect"
	"time"

	"github.com/luminyra/coll"

	"github.com/luminyra/codec"
	"github.com/luminyra/codec/internal/fields"
	"github.com/luminyra/codec/internal/limit"
)

var (
	timeType     = reflect.TypeFor[time.Time]()
	durationType = reflect.TypeFor[time.Duration]()
	ratType      = reflect.TypeFor[big.Rat]()
)

// spec reads avro tags. Embedded structs are fields of their own name.
var spec = fields.Spec{Tag: "avro"}

// fieldsOf maps Avro field names to struct fields. The avro tag sets the
// name, "-" skips a field, and untagged exported fields use the Go name.
// Two fields with the same name are an error, since either could be encoded.
func fieldsOf(t reflect.Type) (map[string]*fields.Field, error) {
	set := fields.Of(t, &spec)
	if len(set.ByName) == len(set.List) {
		return set.ByName, nil // no name repeats, as nothing is promoted
	}
	for _, f := range set.List {
		if set.ByName[f.Name].Ambiguous {
			return nil, fmt.Errorf("avro: %v has more than one field named %q: %w", t, f.Name, codec.ErrUnsupportedType)
		}
	}
	return set.ByName, nil
}

// natural converts a generic value of schema s to the Go value stored in an
// interface: records and maps become map[string]any, arrays []any, and
// logical types their Go types. Maps, slices and byte slices are copied, so
// shared defaults are never aliased.
func natural(s *schema, v any) any {
	if u, ok := v.(unionValue); ok {
		return natural(s.branches[u.index], u.value)
	}
	if v == nil {
		return nil
	}
	if lv, ok := logicalValue(s, v); ok {
		return lv
	}
	switch s.kind {
	case kindInt:
		return int(v.(int32))
	case kindBytes, kindFixed:
		return append([]byte(nil), v.([]byte)...)
	case kindRecord:
		in := v.(map[string]any)
		out := make(map[string]any, len(in))
		for _, f := range s.fields {
			out[f.name] = natural(f.typ, in[f.name])
		}
		return out
	case kindMap:
		return coll.MapValues(v.(map[string]any), func(item any) any { return natural(s.values, item) })
	case kindArray:
		return coll.Map(v.([]any), func(item any) any { return natural(s.items, item) })
	}
	return v
}

func logicalValue(s *schema, v any) (any, bool) {
	switch s.logical {
	case "date":
		return time.Unix(int64(v.(int32))*86400, 0).UTC(), true
	case "time-millis":
		return time.Duration(v.(int32)) * time.Millisecond, true
	case "time-micros":
		return time.Duration(v.(int64)) * time.Microsecond, true
	case "timestamp-millis", "local-timestamp-millis":
		return time.UnixMilli(v.(int64)).UTC(), true
	case "timestamp-micros", "local-timestamp-micros":
		return time.UnixMicro(v.(int64)).UTC(), true
	case "timestamp-nanos", "local-timestamp-nanos":
		return time.Unix(0, v.(int64)).UTC(), true
	case "decimal":
		unscaled := twosComplement(v.([]byte))
		return new(big.Rat).SetFrac(unscaled, new(big.Int).Exp(big.NewInt(10), big.NewInt(int64(s.scale)), nil)), true
	}
	return nil, false
}

func twosComplement(b []byte) *big.Int {
	n := new(big.Int).SetBytes(b)
	if len(b) > 0 && b[0]&0x80 != 0 {
		n.Sub(n, new(big.Int).Lsh(big.NewInt(1), uint(8*len(b))))
	}
	return n
}

type assigner struct{ limit.Budget }

// assign stores generic value v of reader schema s in dst. Depth counts the
// enclosing records, arrays and maps, as in decoding, and also pointers to
// pointers, so a self-referential type such as type P *P cannot recurse
// without end.
func (a *assigner) assign(s *schema, v any, dst reflect.Value, depth int) error {
	if depth > limit.MaxDepth {
		return errDepth
	}
	if k := dst.Kind(); (k == reflect.Struct || k == reflect.Pointer) && (dst.Type() == unionType || dst.Type() == unionPtrType) {
		assignUnion(s, v, dst)
		return nil
	}
	if u, ok := v.(unionValue); ok {
		return a.assign(s.branches[u.index], u.value, dst, depth)
	}
	switch dst.Kind() {
	case reflect.Interface:
		n := natural(s, v)
		if n == nil {
			dst.SetZero()
			return nil
		}
		if !reflect.TypeOf(n).AssignableTo(dst.Type()) {
			return mismatch(s, dst)
		}
		dst.Set(reflect.ValueOf(n))
		return nil
	case reflect.Pointer:
		if v == nil {
			dst.SetZero()
			return nil
		}
		if dst.IsNil() {
			if err := a.Charge(1, dst.Type().Elem().Size()); err != nil {
				return err
			}
			dst.Set(reflect.New(dst.Type().Elem()))
		}
		if dst.Type().Elem().Kind() == reflect.Pointer {
			depth++
		}
		return a.assign(s, v, dst.Elem(), depth)
	}
	if v == nil {
		switch dst.Kind() {
		case reflect.Map, reflect.Slice:
			dst.SetZero()
			return nil
		}
		return mismatch(s, dst)
	}
	if s.logical != "" {
		if lv, _ := logicalValue(s, v); lv != nil {
			if ok, err := assignLogical(lv, dst); ok || err != nil {
				return err
			}
		}
	}
	switch s.kind {
	case kindBoolean:
		if dst.Kind() == reflect.Bool {
			dst.SetBool(v.(bool))
			return nil
		}
	case kindInt, kindLong:
		n, _ := v.(int64)
		if i, ok := v.(int32); ok {
			n = int64(i)
		}
		return assignInt(s, n, dst)
	case kindFloat, kindDouble:
		f, _ := v.(float64)
		if f32, ok := v.(float32); ok {
			f = float64(f32)
		}
		if dst.Kind() == reflect.Float32 || dst.Kind() == reflect.Float64 {
			dst.SetFloat(f)
			return nil
		}
	case kindString, kindEnum:
		if dst.Kind() == reflect.String {
			dst.SetString(v.(string))
			return nil
		}
	case kindBytes, kindFixed:
		b := v.([]byte)
		switch {
		case dst.Kind() == reflect.Slice && dst.Type().Elem().Kind() == reflect.Uint8:
			dst.SetBytes(append([]byte(nil), b...))
			return nil
		case dst.Kind() == reflect.Array && dst.Type().Elem().Kind() == reflect.Uint8 && dst.Len() == len(b):
			reflect.Copy(dst, reflect.ValueOf(b))
			return nil
		}
	case kindRecord:
		return a.assignRecord(s, v.(map[string]any), dst, depth)
	case kindMap:
		return a.assignMap(s, v.(map[string]any), dst, func(string) *schema { return s.values }, depth)
	case kindArray:
		return a.assignArray(s, v.([]any), dst, depth)
	}
	return mismatch(s, dst)
}

func mismatch(s *schema, dst reflect.Value) error {
	switch dst.Kind() {
	case reflect.Chan, reflect.Func, reflect.Complex64, reflect.Complex128, reflect.UnsafePointer:
		return fmt.Errorf("avro: cannot decode %s into %v: %w", s.display(), dst.Type(), codec.ErrUnsupportedType)
	}
	return fmt.Errorf("avro: cannot decode %s into %v", s.display(), dst.Type())
}

func assignLogical(v any, dst reflect.Value) (bool, error) {
	switch lv := v.(type) {
	case time.Time:
		if dst.Type() == timeType {
			dst.Set(reflect.ValueOf(lv))
			return true, nil
		}
	case time.Duration:
		if dst.Type() == durationType {
			dst.SetInt(int64(lv))
			return true, nil
		}
	case *big.Rat:
		if dst.Type() == ratType {
			dst.Set(reflect.ValueOf(*lv))
			return true, nil
		}
	}
	return false, nil
}

func assignInt(s *schema, n int64, dst reflect.Value) error {
	switch dst.Kind() {
	case reflect.Int, reflect.Int8, reflect.Int16, reflect.Int32, reflect.Int64:
		if dst.OverflowInt(n) {
			return fmt.Errorf("avro: %d overflows %v", n, dst.Type())
		}
		dst.SetInt(n)
		return nil
	case reflect.Uint, reflect.Uint8, reflect.Uint16, reflect.Uint32, reflect.Uint64:
		if n < 0 || dst.OverflowUint(uint64(n)) {
			return fmt.Errorf("avro: %d overflows %v", n, dst.Type())
		}
		dst.SetUint(uint64(n))
		return nil
	case reflect.Float32, reflect.Float64:
		if math.Abs(float64(n)) <= 1<<53 {
			dst.SetFloat(float64(n))
			return nil
		}
	}
	return mismatch(s, dst)
}

func (a *assigner) assignRecord(s *schema, rec map[string]any, dst reflect.Value, depth int) error {
	switch dst.Kind() {
	case reflect.Struct:
		index, err := fieldsOf(dst.Type())
		if err != nil {
			return err
		}
		for _, f := range s.fields {
			field, ok := index[f.name]
			if !ok {
				continue // the Go type does not need this field
			}
			if err := a.assign(f.typ, rec[f.name], dst.FieldByIndex(field.Index), depth+1); err != nil {
				return inField(err, s.name, f.name, -1)
			}
		}
		return nil
	case reflect.Map:
		byField := make(map[string]*schema, len(s.fields))
		for _, f := range s.fields {
			byField[f.name] = f.typ
		}
		return a.assignMap(s, rec, dst, func(k string) *schema { return byField[k] }, depth)
	}
	return mismatch(s, dst)
}

// assignMap fills a map with string keys, decoding each value with the schema
// that valueSchema returns for its key.
func (a *assigner) assignMap(s *schema, m map[string]any, dst reflect.Value, valueSchema func(key string) *schema, depth int) error {
	t := dst.Type()
	if t.Kind() != reflect.Map || t.Key().Kind() != reflect.String {
		return mismatch(s, dst)
	}
	if err := a.Charge(len(m), dst.Type().Elem().Size()+dst.Type().Key().Size()); err != nil {
		return err
	}
	if dst.IsNil() {
		dst.Set(reflect.MakeMapWithSize(t, len(m)))
	}
	for k, v := range m {
		item := reflect.New(t.Elem()).Elem()
		if err := a.assign(valueSchema(k), v, item, depth+1); err != nil {
			return err
		}
		dst.SetMapIndex(reflect.ValueOf(k).Convert(t.Key()), item)
	}
	return nil
}

func (a *assigner) assignArray(s *schema, items []any, dst reflect.Value, depth int) error {
	switch dst.Kind() {
	case reflect.Slice:
		if err := a.Charge(len(items), dst.Type().Elem().Size()); err != nil {
			return err
		}
		out := reflect.MakeSlice(dst.Type(), len(items), len(items))
		for i, item := range items {
			if err := a.assign(s.items, item, out.Index(i), depth+1); err != nil {
				return err
			}
		}
		dst.Set(out)
		return nil
	case reflect.Array:
		if dst.Len() != len(items) {
			return fmt.Errorf("avro: array of %d items does not fit %v", len(items), dst.Type())
		}
		for i, item := range items {
			if err := a.assign(s.items, item, dst.Index(i), depth+1); err != nil {
				return err
			}
		}
		return nil
	}
	return mismatch(s, dst)
}
