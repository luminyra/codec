package toml

import (
	"errors"
	"fmt"
	"math"
	"strconv"
	"strings"
	"time"

	"github.com/luminyra/codec/internal/tree"
)

// Marshal encodes v as a TOML 1.0 document. The root must be a struct or a
// map with string keys, or a pointer to one. Keys are written in lexical order.
// Nested maps and structs are written as inline tables.
//
// Exported fields use their Go names unless renamed by a toml tag. The "-"
// tag skips a field, and the "omitempty" option skips empty fields. TOML has
// no null value, so a key whose value is nil, such as a nil pointer, slice or
// map, is left out, which Unmarshal reads back as the same nil. A nil item of
// an array is an error.
//
// A time.Time is written as an offset date-time, retaining its nanoseconds
// and UTC offset. A time.Duration, []byte, or encoding.TextMarshaler is
// written as a UTF-8 string. Integers must fit in a signed 64-bit value.
func Marshal(v any) ([]byte, error) {
	root, err := tree.Encode(v, "toml")
	if err != nil {
		return nil, fmt.Errorf("toml: %w", err)
	}
	if root.Kind != tree.Map {
		return nil, errors.New("toml: document root must be a table")
	}
	var b strings.Builder
	if err := writeEntries(&b, root, "\n"); err != nil {
		return nil, fmt.Errorf("toml: %w", err)
	}
	if b.Len() != 0 {
		b.WriteByte('\n')
	}
	return []byte(b.String()), nil
}

func writeEntries(b *strings.Builder, table *tree.Node, separator string) error {
	written := 0
	for _, key := range table.Keys {
		if table.Fields[key].Kind == tree.Null {
			continue
		}
		if written != 0 {
			b.WriteString(separator)
		}
		written++
		if bareKey(key) {
			b.WriteString(key)
		} else {
			writeString(b, key)
		}
		b.WriteString(" = ")
		if err := writeValue(b, table.Fields[key]); err != nil {
			return fmt.Errorf("%q: %w", key, err)
		}
	}
	return nil
}

func bareKey(key string) bool {
	for i := range len(key) {
		if !isBare(key[i]) {
			return false
		}
	}
	return key != ""
}

func writeValue(b *strings.Builder, n *tree.Node) error {
	switch n.Kind {
	case tree.Null:
		return errors.New("TOML cannot represent null")
	case tree.Map:
		b.WriteByte('{')
		if err := writeEntries(b, n, ", "); err != nil {
			return err
		}
		b.WriteByte('}')
	case tree.List:
		b.WriteByte('[')
		for i, item := range n.Items {
			if i != 0 {
				b.WriteString(", ")
			}
			if err := writeValue(b, item); err != nil {
				return fmt.Errorf("[%d]: %w", i, err)
			}
		}
		b.WriteByte(']')
	case tree.Scalar:
		switch v := n.Value.(type) {
		case string:
			writeString(b, v)
		case bool:
			b.WriteString(strconv.FormatBool(v))
		case int64:
			b.WriteString(strconv.FormatInt(v, 10))
		case uint64:
			if v > math.MaxInt64 {
				return fmt.Errorf("integer %d exceeds the TOML signed 64-bit range", v)
			}
			b.WriteString(strconv.FormatUint(v, 10))
		case float64:
			b.WriteString(formatFloat(v))
		case time.Time:
			data, err := v.MarshalText()
			if err != nil {
				return err
			}
			b.Write(data)
		default:
			return fmt.Errorf("unsupported scalar type %T", v)
		}
	}
	return nil
}

func formatFloat(f float64) string {
	switch {
	case math.IsNaN(f):
		if math.Signbit(f) {
			return "-nan"
		}
		return "nan"
	case math.IsInf(f, -1):
		return "-inf"
	case math.IsInf(f, 1):
		return "inf"
	}
	s := strconv.FormatFloat(f, 'g', -1, 64)
	if !strings.ContainsAny(s, ".e") {
		s += ".0" // Keep integer-valued floats and negative zero as floats.
	}
	return s
}

func writeString(b *strings.Builder, s string) {
	b.WriteByte('"')
	for _, r := range s {
		switch {
		case r == '"' || r == '\\':
			b.WriteByte('\\')
			b.WriteRune(r)
		case r < 0x20 || r == 0x7f:
			fmt.Fprintf(b, "\\u%04X", r)
		default:
			b.WriteRune(r)
		}
	}
	b.WriteByte('"')
}
