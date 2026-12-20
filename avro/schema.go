package avro

import (
	"bytes"
	"encoding/json/jsontext"
	"errors"
	"fmt"
	"io"
	"slices"
	"strconv"
	"strings"

	"github.com/luminyra/fp"
)

type kind uint8

const (
	kindNull kind = iota
	kindBoolean
	kindInt
	kindLong
	kindFloat
	kindDouble
	kindBytes
	kindString
	kindRecord
	kindEnum
	kindArray
	kindMap
	kindUnion
	kindFixed
)

var primitives = map[string]kind{
	"null": kindNull, "boolean": kindBoolean, "int": kindInt, "long": kindLong,
	"float": kindFloat, "double": kindDouble, "bytes": kindBytes, "string": kindString,
}

func (k kind) String() string {
	return [...]string{"null", "boolean", "int", "long", "float", "double", "bytes", "string",
		"record", "enum", "array", "map", "union", "fixed"}[k]
}

// schema is a parsed Avro schema. Named schemas are shared by pointer, so
// recursive records form cycles.
type schema struct {
	kind     kind
	name     string // full name of a record, enum or fixed
	aliases  []string
	fields   []*field  // record
	symbols  []string  // enum
	enumDef  string    // enum default symbol, if any
	items    *schema   // array
	values   *schema   // map
	branches []*schema // union
	size     int       // fixed

	logical   string // a recognized logical type, or empty
	precision int    // decimal
	scale     int    // decimal
}

type field struct {
	name    string
	aliases []string
	typ     *schema
	def     fp.Option[any] // default in the generic representation; Some(nil) is a null default
}

// shortName returns the unqualified name used when matching named schemas
// across versions, as the specification permits.
func shortName(full string) string {
	if _, name, ok := strings.CutLast(full, "."); ok {
		return name
	}
	return full
}

func (s *schema) display() string {
	if s.name != "" {
		return s.name
	}
	return s.kind.String()
}

type parser struct {
	names map[string]*schema
}

func parse(text string) (*schema, error) {
	dec := jsontext.NewDecoder(strings.NewReader(text))
	raw, err := readJSON(dec)
	if err != nil {
		return nil, errors.New("expected an Avro schema in JSON")
	}
	if _, err := dec.ReadToken(); err != io.EOF {
		return nil, errors.New("expected a single Avro schema in JSON")
	}
	p := parser{names: map[string]*schema{}}
	return p.parse(raw, "")
}

// number is a JSON number with its original digits, so integer defaults
// keep their precision.
type number string

func (n number) Int64() (int64, error)     { return strconv.ParseInt(string(n), 10, 64) }
func (n number) Float64() (float64, error) { return strconv.ParseFloat(string(n), 64) }

// readJSON reads one JSON value as nil, bool, number, string, []any or
// map[string]any. Object names must be unique.
func readJSON(dec *jsontext.Decoder) (any, error) {
	tok, err := dec.ReadToken()
	if err != nil {
		return nil, err
	}
	switch tok.Kind() {
	case 'n':
		return nil, nil
	case 'f', 't':
		return tok.Bool(), nil
	case '"':
		return tok.String(), nil
	case '0':
		return number(tok.String()), nil
	case '[':
		list := []any{}
		for dec.PeekKind() != ']' {
			v, err := readJSON(dec)
			if err != nil {
				return nil, err
			}
			list = append(list, v)
		}
		_, err := dec.ReadToken()
		return list, err
	default: // '{'; the decoder rejects a closing delimiter here
		obj := map[string]any{}
		for dec.PeekKind() != '}' {
			tok, err := dec.ReadToken()
			if err != nil {
				return nil, err
			}
			name := tok.String()
			v, err := readJSON(dec)
			if err != nil {
				return nil, err
			}
			obj[name] = v
		}
		_, err := dec.ReadToken()
		return obj, err
	}
}

func (p *parser) parse(raw any, namespace string) (*schema, error) {
	switch v := raw.(type) {
	case string:
		return p.reference(v, namespace)
	case []any:
		return p.union(v, namespace)
	case map[string]any:
		return p.object(v, namespace)
	}
	return nil, fmt.Errorf("invalid schema %v", raw)
}

func (p *parser) reference(name, namespace string) (*schema, error) {
	if k, ok := primitives[name]; ok {
		return &schema{kind: k}, nil
	}
	if !strings.Contains(name, ".") && namespace != "" {
		if s, ok := p.names[namespace+"."+name]; ok {
			return s, nil
		}
	}
	if s, ok := p.names[name]; ok {
		return s, nil
	}
	return nil, fmt.Errorf("unknown type %q", name)
}

func (p *parser) union(raw []any, namespace string) (*schema, error) {
	u := &schema{kind: kindUnion}
	seen := map[string]bool{}
	for _, b := range raw {
		s, err := p.parse(b, namespace)
		if err != nil {
			return nil, err
		}
		if s.kind == kindUnion {
			return nil, errors.New("a union may not directly contain another union")
		}
		key := s.kind.String()
		if s.name != "" {
			key = s.name
		}
		if seen[key] {
			return nil, fmt.Errorf("union contains %s more than once", key)
		}
		seen[key] = true
		u.branches = append(u.branches, s)
	}
	if len(u.branches) == 0 {
		return nil, errors.New("a union needs at least one branch")
	}
	return u, nil
}

func (p *parser) object(obj map[string]any, namespace string) (*schema, error) {
	typ, ok := obj["type"].(string)
	if !ok {
		if nested, ok := obj["type"]; ok {
			// {"type": {...}} or {"type": [...]} wraps another schema.
			return p.parse(nested, namespace)
		}
		return nil, errors.New(`schema object needs a "type"`)
	}
	var s *schema
	var err error
	switch typ {
	case "record", "error":
		s, err = p.record(obj, namespace)
	case "enum":
		s, err = p.enum(obj, namespace)
	case "fixed":
		s, err = p.fixed(obj, namespace)
	case "array":
		s = &schema{kind: kindArray}
		s.items, err = p.parseRequired(obj, "items", namespace)
	case "map":
		s = &schema{kind: kindMap}
		s.values, err = p.parseRequired(obj, "values", namespace)
	default:
		k, ok := primitives[typ]
		if !ok {
			s, err = p.reference(typ, namespace)
			if err == nil && len(obj) > 1 {
				return nil, fmt.Errorf("type reference %q cannot carry attributes", typ)
			}
			return s, err
		}
		s = &schema{kind: k}
	}
	if err != nil {
		return nil, err
	}
	if lt, ok := obj["logicalType"].(string); ok {
		applyLogical(s, lt, obj)
	}
	return s, nil
}

func (p *parser) parseRequired(obj map[string]any, key, namespace string) (*schema, error) {
	raw, ok := obj[key]
	if !ok {
		return nil, fmt.Errorf("schema needs %q", key)
	}
	return p.parse(raw, namespace)
}

// define validates a named schema's name and registers it before its body is
// parsed, so that the body may refer to it.
func (p *parser) define(s *schema, obj map[string]any, namespace string) (string, error) {
	name, _ := obj["name"].(string)
	if ns, ok := obj["namespace"].(string); ok {
		namespace = ns
	}
	if !strings.Contains(name, ".") && namespace != "" {
		name = namespace + "." + name
	}
	for part := range strings.SplitSeq(name, ".") {
		if !validName(part) {
			return "", fmt.Errorf("invalid name %q", name)
		}
	}
	if _, ok := primitives[name]; ok {
		return "", fmt.Errorf("name %q redefines a primitive type", name)
	}
	if _, ok := p.names[name]; ok {
		return "", fmt.Errorf("type %q is defined more than once", name)
	}
	s.name = name
	s.aliases = qualifiedAliases(obj["aliases"], namespaceOf(name))
	p.names[name] = s
	return namespaceOf(name), nil
}

func namespaceOf(full string) string {
	if namespace, _, ok := strings.CutLast(full, "."); ok {
		return namespace
	}
	return ""
}

func qualifiedAliases(raw any, namespace string) []string {
	list, _ := raw.([]any)
	var out []string
	for _, a := range list {
		if name, ok := a.(string); ok {
			if !strings.Contains(name, ".") && namespace != "" {
				name = namespace + "." + name
			}
			out = append(out, name)
		}
	}
	return out
}

func validName(name string) bool {
	if name == "" {
		return false
	}
	for i, r := range name {
		letter := r == '_' || ('a' <= r && r <= 'z') || ('A' <= r && r <= 'Z')
		if !letter && (i == 0 || r < '0' || r > '9') {
			return false
		}
	}
	return true
}

func (p *parser) record(obj map[string]any, namespace string) (*schema, error) {
	s := &schema{kind: kindRecord}
	ns, err := p.define(s, obj, namespace)
	if err != nil {
		return nil, err
	}
	rawFields, ok := obj["fields"].([]any)
	if !ok {
		return nil, fmt.Errorf("record %s needs a fields array", s.name)
	}
	seen := map[string]bool{}
	for _, rf := range rawFields {
		fo, ok := rf.(map[string]any)
		if !ok {
			return nil, fmt.Errorf("record %s has an invalid field", s.name)
		}
		name, _ := fo["name"].(string)
		if !validName(name) || seen[name] {
			return nil, fmt.Errorf("record %s has an invalid or duplicate field %q", s.name, name)
		}
		seen[name] = true
		typ, err := p.parseRequired(fo, "type", ns)
		if err != nil {
			return nil, fmt.Errorf("field %s.%s: %w", s.name, name, err)
		}
		f := &field{name: name, typ: typ, aliases: qualifiedAliases(fo["aliases"], "")}
		if raw, ok := fo["default"]; ok {
			def, err := defaultValue(typ, raw)
			if err != nil {
				return nil, fmt.Errorf("field %s.%s default: %w", s.name, name, err)
			}
			f.def = fp.Some(def)
		}
		s.fields = append(s.fields, f)
	}
	return s, nil
}

func (p *parser) enum(obj map[string]any, namespace string) (*schema, error) {
	s := &schema{kind: kindEnum}
	if _, err := p.define(s, obj, namespace); err != nil {
		return nil, err
	}
	raw, ok := obj["symbols"].([]any)
	if !ok {
		return nil, fmt.Errorf("enum %s needs a symbols array", s.name)
	}
	for _, r := range raw {
		sym, _ := r.(string)
		if !validName(sym) || slices.Contains(s.symbols, sym) {
			return nil, fmt.Errorf("enum %s has an invalid or duplicate symbol %q", s.name, sym)
		}
		s.symbols = append(s.symbols, sym)
	}
	if def, ok := obj["default"]; ok {
		sym, _ := def.(string)
		if !slices.Contains(s.symbols, sym) {
			return nil, fmt.Errorf("enum %s default %v is not a symbol", s.name, def)
		}
		s.enumDef = sym
	}
	return s, nil
}

func (p *parser) fixed(obj map[string]any, namespace string) (*schema, error) {
	s := &schema{kind: kindFixed}
	if _, err := p.define(s, obj, namespace); err != nil {
		return nil, err
	}
	size, ok := intAttr(obj, "size")
	if !ok || size < 0 {
		return nil, fmt.Errorf("fixed %s needs a non-negative size", s.name)
	}
	s.size = size
	return s, nil
}

func intAttr(obj map[string]any, key string) (int, bool) {
	n, ok := obj[key].(number)
	if !ok {
		return 0, false
	}
	v, err := n.Int64()
	return int(v), err == nil && int64(int(v)) == v
}

// applyLogical records a logical type when it is valid for the underlying
// type. Invalid logical types are ignored, as the specification requires.
func applyLogical(s *schema, lt string, obj map[string]any) {
	valid := false
	switch lt {
	case "date", "time-millis":
		valid = s.kind == kindInt
	case "time-micros", "timestamp-millis", "timestamp-micros", "timestamp-nanos",
		"local-timestamp-millis", "local-timestamp-micros", "local-timestamp-nanos":
		valid = s.kind == kindLong
	case "uuid":
		valid = s.kind == kindString
	case "decimal":
		precision, ok := intAttr(obj, "precision")
		scale, hasScale := intAttr(obj, "scale")
		if !hasScale {
			scale = 0
		}
		valid = ok && precision > 0 && scale >= 0 && scale <= precision &&
			(s.kind == kindBytes || (s.kind == kindFixed && precision <= maxDecimalDigits(s.size)))
		s.precision, s.scale = precision, scale
	}
	if valid {
		s.logical = lt
	}
}

// maxDecimalDigits is the largest precision a two's-complement value of n bytes holds.
func maxDecimalDigits(n int) int {
	if n <= 0 {
		return 0
	}
	// floor(log10(2^(8n-1) - 1)), using log10(2) ≈ 0.30103.
	return int(float64(8*n-1) * 0.30102999566)
}

// defaultValue converts a JSON default to the generic representation of s.
// A union's default applies to its first branch.
func defaultValue(s *schema, raw any) (any, error) {
	switch s.kind {
	case kindNull:
		if raw == nil {
			return nil, nil
		}
	case kindBoolean:
		if b, ok := raw.(bool); ok {
			return b, nil
		}
	case kindInt:
		if n, ok := raw.(number); ok {
			if v, err := n.Int64(); err == nil && v == int64(int32(v)) {
				return int32(v), nil
			}
		}
	case kindLong:
		if n, ok := raw.(number); ok {
			if v, err := n.Int64(); err == nil && (s.logical != "time-micros" || validMicros(v)) {
				return v, nil
			}
		}
	case kindFloat, kindDouble:
		if n, ok := raw.(number); ok {
			if v, err := n.Float64(); err == nil {
				if s.kind == kindFloat {
					return float32(v), nil
				}
				return v, nil
			}
		}
	case kindString:
		if str, ok := raw.(string); ok {
			return str, nil
		}
	case kindBytes, kindFixed:
		if str, ok := raw.(string); ok {
			b, err := latin1(str)
			if err == nil && (s.kind == kindBytes || len(b) == s.size) {
				return b, nil
			}
		}
	case kindEnum:
		if str, ok := raw.(string); ok && slices.Contains(s.symbols, str) {
			return str, nil
		}
	case kindArray:
		if list, ok := raw.([]any); ok {
			out := make([]any, len(list))
			for i, item := range list {
				v, err := defaultValue(s.items, item)
				if err != nil {
					return nil, err
				}
				out[i] = v
			}
			return out, nil
		}
	case kindMap:
		if obj, ok := raw.(map[string]any); ok {
			out := make(map[string]any, len(obj))
			for k, item := range obj {
				v, err := defaultValue(s.values, item)
				if err != nil {
					return nil, err
				}
				out[k] = v
			}
			return out, nil
		}
	case kindRecord:
		if obj, ok := raw.(map[string]any); ok {
			out := make(map[string]any, len(s.fields))
			for _, f := range s.fields {
				item, present := obj[f.name]
				if !present {
					def, ok := f.def.Get()
					if !ok {
						return nil, fmt.Errorf("record %s default lacks field %s", s.name, f.name)
					}
					out[f.name] = def
					continue
				}
				v, err := defaultValue(f.typ, item)
				if err != nil {
					return nil, err
				}
				out[f.name] = v
			}
			return out, nil
		}
	case kindUnion:
		// The default belongs to the first branch it matches (Avro 1.12).
		var first error
		for i, b := range s.branches {
			v, err := defaultValue(b, raw)
			if err == nil {
				return unionValue{i, v}, nil
			}
			if first == nil {
				first = err
			}
		}
		return nil, first
	}
	return nil, fmt.Errorf("%v is not a valid %s", raw, s.display())
}

// latin1 decodes a JSON string whose code points 0-255 are bytes, which is how
// Avro writes bytes and fixed defaults.
func latin1(s string) ([]byte, error) {
	var b bytes.Buffer
	for _, r := range s {
		if r > 0xff {
			return nil, fmt.Errorf("code point %U is not a byte", r)
		}
		b.WriteByte(byte(r))
	}
	return b.Bytes(), nil
}
