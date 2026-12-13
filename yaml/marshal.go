package yaml

import (
	"bytes"
	"errors"
	"fmt"
	"math"
	"strconv"
	"strings"
	"unicode/utf8"

	"github.com/luminyra/codec/internal/tree"
)

// Marshal encodes v as one YAML document ending in a newline.
//
// Struct fields follow the same yaml tags and embedding rules as [Unmarshal].
// Maps must have string keys. Strings, including durations and values from
// encoding.TextMarshaler, are double-quoted. Nil values encode as null.
// Mapping keys are sorted and must fit YAML's limit of 1024 characters on
// one line. Marshal uses a shorter spelling when double quotes do not fit.
func Marshal(v any) ([]byte, error) {
	root, err := tree.Encode(v, "yaml")
	if err == nil {
		var out bytes.Buffer
		if err = writeNode(&out, root, "", false); err == nil {
			return out.Bytes(), nil
		}
	}
	return nil, fmt.Errorf("yaml: %w", err)
}

// A nested block collection starts on the line after its key or dash.
// A scalar or empty collection fits on the same line.
func writeNode(out *bytes.Buffer, n *tree.Node, indent string, nested bool) error {
	if nested {
		if len(n.Keys) > 0 || len(n.Items) > 0 {
			out.WriteByte('\n')
		} else {
			out.WriteByte(' ')
		}
	}
	switch n.Kind {
	case tree.Map:
		if len(n.Keys) == 0 {
			out.WriteString("{}\n")
		}
		for _, key := range n.Keys {
			scalar, err := keyScalar(key)
			if err != nil {
				return err
			}
			out.WriteString(indent)
			out.WriteString(scalar)
			out.WriteByte(':')
			if err := writeNode(out, n.Fields[key], indent+"  ", true); err != nil {
				return err
			}
		}
	case tree.List:
		if len(n.Items) == 0 {
			out.WriteString("[]\n")
		}
		for _, item := range n.Items {
			out.WriteString(indent)
			out.WriteByte('-')
			if err := writeNode(out, item, indent+"  ", true); err != nil {
				return err
			}
		}
	case tree.Null:
		out.WriteString("null\n")
	case tree.Scalar:
		switch v := n.Value.(type) {
		case string:
			out.WriteString(strconv.Quote(v))
		case bool:
			out.WriteString(strconv.FormatBool(v))
		case int64:
			out.WriteString(strconv.FormatInt(v, 10))
		case uint64:
			out.WriteString(strconv.FormatUint(v, 10))
		case float64:
			out.WriteString(formatFloat(v))
		}
		out.WriteByte('\n')
	}
	return nil
}

var errKeyTooLong = errors.New("yaml: mapping key cannot be written within 1024 characters")

func keyScalar(key string) (string, error) {
	size := utf8.RuneCountInString(key)
	if size > maxKeyChars {
		return "", errKeyTooLong
	}
	quoted := strconv.Quote(key)
	if utf8.RuneCountInString(quoted) <= maxKeyChars {
		return quoted, nil
	}
	if size+2 <= maxKeyChars {
		if size+2+strings.Count(key, "'") <= maxKeyChars && strings.IndexFunc(key, needsKeyEscape) == -1 {
			return "'" + strings.ReplaceAll(key, "'", "''") + "'", nil
		}
		if quoted := compactQuotedKey(key); utf8.RuneCountInString(quoted) <= maxKeyChars {
			return quoted, nil
		}
	}
	// A plain key must still represent this exact string. Use the same
	// block grammar as the reader, including comments and document markers.
	if strings.IndexFunc(key, needsKeyEscape) == -1 && !strings.ContainsRune(key, '\ufeff') {
		if value, _ := resolve(key); value == key {
			m, err := parse([]byte(key + ": null"))
			if err == nil && m.Kind == tree.Map && len(m.Keys) == 1 && m.Keys[0] == key {
				return key, nil
			}
		}
	}
	return "", errKeyTooLong
}

// A Go string literal may use six characters for a rune that YAML allows
// literally or for which YAML has a two-character escape.
func compactQuotedKey(key string) string {
	var b strings.Builder
	b.WriteByte('"')
	for _, r := range key {
		switch {
		case keyEscapes[r] != "":
			b.WriteString(keyEscapes[r])
		case !needsKeyEscape(r):
			b.WriteRune(r)
		case r < 256:
			fmt.Fprintf(&b, "\\x%02x", r)
		default:
			fmt.Fprintf(&b, "\\u%04x", r)
		}
	}
	b.WriteByte('"')
	return b.String()
}

// Short YAML escapes that help a double-quoted key fit the length limit.
var keyEscapes = map[rune]string{
	'"': `\"`, '\\': `\\`, '\x00': `\0`, '\a': `\a`, '\b': `\b`,
	'\n': `\n`, '\v': `\v`, '\f': `\f`, '\r': `\r`, '\x1b': `\e`,
}

// A key cannot contain physical line breaks or non-printable YAML characters.
func needsKeyEscape(r rune) bool {
	return r < 0x20 && r != '\t' || r >= 0x7f && r <= 0x9f && r != 0x85 ||
		r == '\ufffe' || r == '\uffff'
}

func formatFloat(v float64) string {
	switch {
	case math.IsNaN(v):
		return ".nan"
	case math.IsInf(v, 1):
		return ".inf"
	case math.IsInf(v, -1):
		return "-.inf"
	}
	s := strconv.FormatFloat(v, 'g', -1, 64)
	// Keep the float type visible even for whole numbers and powers of ten.
	mantissa, exponent, scientific := strings.Cut(s, "e")
	if !strings.Contains(mantissa, ".") {
		mantissa += ".0"
	}
	if scientific {
		return mantissa + "e" + exponent
	}
	return mantissa
}
