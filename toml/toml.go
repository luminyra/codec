// Package toml encodes and strictly decodes TOML 1.0 configuration files.
// [Marshal] writes Go structs and string-keyed maps as TOML tables.
//
// [Unmarshal] reads TOML 1.0 into a Go value. A key that matches no field
// is an error, so a misspelled key fails at startup instead of being ignored.
// Its signature fits github.com/luminyra/conf:
//
//	conf.File("app.toml", toml.Unmarshal)
package toml

import (
	"errors"
	"fmt"
	"math"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/luminyra/codec/internal/format"
	"github.com/luminyra/codec/internal/limit"
	"github.com/luminyra/codec/internal/tree"
)

// Unmarshal decodes the TOML 1.0 document data into the value v points to.
//
// A table is stored in a struct, matching keys to the fields named by their
// toml tags, or by their Go names, exactly; a key that matches no field is an
// error. An embedded struct without a name in its tag has its fields
// promoted. A table is also stored in a map with string keys, a TOML array
// in a slice or a Go array of matching length, and any value in an any.
//
// Values must have the type the field needs: a TOML string goes to a string,
// a [time.Duration] such as "30s", a []byte, or a type that implements
// [encoding.TextUnmarshaler]; an integer to an integer or float field that
// can hold it; a float to a float field; a boolean to a bool; and a date-time
// to a [time.Time]. Local date-times, dates and times are in [time.Local].
// A local value that does not exist there during a clock change cannot be
// stored in a time.Time. Fractional seconds beyond nanoseconds are truncated.
// In an any, a local date or time stays a string with its original text and
// an offset date-time becomes a time.Time.
//
// Fields that data does not mention keep their values: maps are merged and
// arrays replace slices. Unmarshal reports a syntax error with its line, or
// every value that does not fit, each with its line and key. An error names
// keys and never quotes a value, which may be a password; only the error of a
// type's own UnmarshalText method is passed on as it is. Tables and
// arrays nest up to 512 levels, and a dotted key has at most 512 parts.
func Unmarshal(data []byte, v any) error {
	root, err := parse(data)
	if err == nil {
		err = tree.Decode(root, v, "toml", nil, len(data))
	}
	if err != nil {
		return format.Malformed(fmt.Errorf("toml: %w", err))
	}
	return nil
}

// def records how a table or array came to be, which decides whether the
// document may still add to it.
type def uint8

const (
	implicit      def = iota // a table created as the parent of a [header]
	header                   // a table defined by [header] or [[header]]
	dotted                   // a table defined by dotted keys
	closed                   // an inline table or a static array
	arrayOfTables            // an array defined by [[header]]
)

type parser struct {
	src   []byte
	pos   int
	line  int
	root  *tree.Node
	defs  map[*tree.Node]def
	depth int // open arrays and inline tables
}

// syntaxError is raised with panic inside the parser and returned by parse.
type syntaxError struct{ err error }

func (p *parser) fail(format string, args ...any) {
	panic(syntaxError{fmt.Errorf("line %d: %s", p.line, fmt.Sprintf(format, args...))})
}

func parse(src []byte) (root *tree.Node, err error) {
	if !utf8.Valid(src) {
		return nil, errors.New("document is not valid UTF-8")
	}
	p := &parser{src: src, line: 1, root: tree.NewMap(1), defs: map[*tree.Node]def{}}
	defer func() {
		if r := recover(); r != nil {
			e, ok := r.(syntaxError)
			if !ok {
				panic(r)
			}
			root, err = nil, e.err
		}
	}()
	p.defs[p.root] = header
	table := p.root
	for {
		p.skipBlank()
		switch {
		case p.pos == len(p.src):
			return p.root, nil
		case p.at("[["):
			table = p.arrayTable()
		case p.peek() == '[':
			table = p.table()
		default:
			p.keyValue(table)
		}
		p.endLine()
	}
}

// at reports whether the input continues with s.
func (p *parser) at(s string) bool {
	return len(p.src)-p.pos >= len(s) && string(p.src[p.pos:p.pos+len(s)]) == s
}

func (p *parser) peek() byte {
	if p.pos < len(p.src) {
		return p.src[p.pos]
	}
	return 0
}

func (p *parser) expect(c byte, what string) {
	if p.peek() != c {
		p.fail("expected %s", what)
	}
	p.pos++
}

func (p *parser) skipSpace() {
	for c := p.peek(); c == ' ' || c == '\t'; c = p.peek() {
		p.pos++
	}
}

// skipComment skips a comment up to, not including, the end of the line.
func (p *parser) skipComment() {
	if p.peek() != '#' {
		return
	}
	for p.pos < len(p.src) && p.src[p.pos] != '\n' {
		if c := p.src[p.pos]; c == '\r' && p.pos+1 < len(p.src) && p.src[p.pos+1] == '\n' {
			return
		} else if isControl(c) {
			p.fail("control character in comment")
		}
		p.pos++
	}
}

// newline consumes a line ending and reports whether there was one.
func (p *parser) newline() bool {
	switch {
	case p.peek() == '\n':
		p.pos++
	case p.at("\r\n"):
		p.pos += 2
	default:
		return false
	}
	p.line++
	return true
}

// skipBlank skips whitespace, comments and line endings.
func (p *parser) skipBlank() {
	for {
		p.skipSpace()
		p.skipComment()
		if !p.newline() {
			return
		}
	}
}

func (p *parser) endLine() {
	p.skipSpace()
	p.skipComment()
	if p.pos < len(p.src) && !p.newline() {
		p.fail("expected the end of the line")
	}
}

func isControl(c byte) bool { return c < 0x20 && c != '\t' || c == 0x7f }

func isBare(c byte) bool {
	return 'a' <= c && c <= 'z' || 'A' <= c && c <= 'Z' || '0' <= c && c <= '9' || c == '_' || c == '-'
}

// key parses a dotted key such as a."b.c".d into its parts.
func (p *parser) key() []string {
	var parts []string
	for {
		p.skipSpace()
		switch c := p.peek(); {
		case c == '"':
			parts = append(parts, p.basicString())
		case c == '\'':
			parts = append(parts, p.literalString())
		case isBare(c):
			start := p.pos
			for isBare(p.peek()) {
				p.pos++
			}
			parts = append(parts, string(p.src[start:p.pos]))
		default:
			p.fail("expected a key")
		}
		p.skipSpace()
		if p.peek() != '.' {
			return parts
		}
		if len(parts) == limit.MaxDepth {
			p.fail("key has more than %d parts", limit.MaxDepth)
		}
		p.pos++
	}
}

func (p *parser) keyValue(table *tree.Node) {
	line := p.line
	key := p.key()
	p.expect('=', "= after the key")
	p.skipSpace()
	p.assign(table, key, p.value(), line)
}

// assign sets the dotted key in table, defining the tables on the way.
func (p *parser) assign(table *tree.Node, key []string, v *tree.Node, line int) {
	for i, k := range key[:len(key)-1] {
		child := table.Fields[k]
		switch {
		case child == nil:
			child = tree.NewMap(line)
			p.defs[child] = dotted
			table.Set(k, child)
		case child.Kind == tree.Map && p.defs[child] == implicit:
			// A previous header created this parent. This dotted key defines it.
			p.defs[child] = dotted
		case child.Kind != tree.Map || p.defs[child] != dotted:
			p.fail("key %q is already defined", strings.Join(key[:i+1], "."))
		}
		table = child
	}
	last := key[len(key)-1]
	if table.Fields[last] != nil {
		p.fail("key %q is defined twice", strings.Join(key, "."))
	}
	table.Set(last, v)
}

// descend returns the table that a [header] path walks through, creating it
// if needed.
func (p *parser) descend(table *tree.Node, key []string, i int) *tree.Node {
	child := table.Fields[key[i]]
	switch {
	case child == nil:
		child = tree.NewMap(p.line)
		p.defs[child] = implicit
		table.Set(key[i], child)
	case child.Kind == tree.List && p.defs[child] == arrayOfTables:
		child = child.Items[len(child.Items)-1]
	case child.Kind != tree.Map || p.defs[child] == closed:
		p.fail("key %q is not a table that can be extended", strings.Join(key[:i+1], "."))
	}
	return child
}

func (p *parser) headerKey(closing string) []string {
	key := p.key()
	if !p.at(closing) {
		p.fail("expected %s after the table name", closing)
	}
	p.pos += len(closing)
	return key
}

// table parses a [header] and returns the table it defines.
func (p *parser) table() *tree.Node {
	p.pos++
	key := p.headerKey("]")
	t := p.root
	for i := range len(key) - 1 {
		t = p.descend(t, key, i)
	}
	last := key[len(key)-1]
	child := t.Fields[last]
	switch {
	case child == nil:
		child = tree.NewMap(p.line)
		t.Set(last, child)
	case child.Kind != tree.Map || p.defs[child] != implicit:
		p.fail("table %q is defined twice", strings.Join(key, "."))
	}
	p.defs[child] = header
	return child
}

// arrayTable parses a [[header]] and returns the new table it appends.
func (p *parser) arrayTable() *tree.Node {
	p.pos += 2
	key := p.headerKey("]]")
	t := p.root
	for i := range len(key) - 1 {
		t = p.descend(t, key, i)
	}
	last := key[len(key)-1]
	list := t.Fields[last]
	switch {
	case list == nil:
		list = &tree.Node{Kind: tree.List, Line: p.line}
		p.defs[list] = arrayOfTables
		t.Set(last, list)
	case list.Kind != tree.List || p.defs[list] != arrayOfTables:
		p.fail("key %q is not an array of tables", strings.Join(key, "."))
	}
	item := tree.NewMap(p.line)
	p.defs[item] = header
	list.Items = append(list.Items, item)
	return item
}

func (p *parser) value() *tree.Node {
	line := p.line
	switch c := p.peek(); c {
	case '"':
		var s string
		if p.at(`"""`) {
			s = p.multilineString('"')
		} else {
			s = p.basicString()
		}
		return &tree.Node{Kind: tree.Scalar, Line: line, Value: s, Quoted: true}
	case '\'':
		var s string
		if p.at("'''") {
			s = p.multilineString('\'')
		} else {
			s = p.literalString()
		}
		return &tree.Node{Kind: tree.Scalar, Line: line, Value: s, Quoted: true}
	case '[':
		return p.array()
	case '{':
		return p.inlineTable()
	}
	tok := p.token()
	var v any
	switch {
	case tok == "true" || tok == "false":
		v = tok == "true"
	case isDateTime(tok):
		v = p.dateTime(tok)
	default:
		v = p.number(tok)
	}
	return &tree.Node{Kind: tree.Scalar, Line: line, Value: v}
}

// token returns the text of a bare value: a boolean, number or date-time.
func (p *parser) token() string {
	start := p.pos
	for c := p.peek(); isBare(c) || c == '.' || c == '+' || c == ':'; c = p.peek() {
		p.pos++
	}
	// A date and a time may be separated by a space.
	if p.pos-start == 10 && isDateTime(string(p.src[start:p.pos])) &&
		p.peek() == ' ' && p.pos+1 < len(p.src) && isDigit(p.src[p.pos+1]) {
		p.pos++
		for c := p.peek(); isBare(c) || c == '.' || c == '+' || c == ':'; c = p.peek() {
			p.pos++
		}
	}
	if p.pos == start {
		p.fail("expected a value")
	}
	return string(p.src[start:p.pos])
}

func isDigit(c byte) bool { return '0' <= c && c <= '9' }
func isHex(c byte) bool   { return isDigit(c) || 'a' <= c && c <= 'f' || 'A' <= c && c <= 'F' }
func isOct(c byte) bool   { return '0' <= c && c <= '7' }
func isBin(c byte) bool   { return c == '0' || c == '1' }

// digits returns the end of the digits of class starting at i, which may be
// separated by single underscores, and whether there was at least one.
func digits(s string, i int, class func(byte) bool) (int, bool) {
	if i >= len(s) || !class(s[i]) {
		return i, false
	}
	for i++; i < len(s); i++ {
		if s[i] == '_' && i+1 < len(s) && class(s[i+1]) {
			i++
		} else if !class(s[i]) {
			break
		}
	}
	return i, true
}

// invalidValue does not quote the value, which may be a password that lacks
// its quotes.
const invalidValue = "invalid value; put strings in quotes"

func (p *parser) number(tok string) any {
	switch tok {
	case "inf", "+inf":
		return math.Inf(1)
	case "-inf":
		return math.Inf(-1)
	case "nan", "+nan":
		return math.NaN()
	case "-nan":
		return math.Copysign(math.NaN(), -1)
	}
	if len(tok) > 2 && tok[0] == '0' {
		var base int
		var class func(byte) bool
		switch tok[1] {
		case 'x':
			base, class = 16, isHex
		case 'o':
			base, class = 8, isOct
		case 'b':
			base, class = 2, isBin
		}
		if base != 0 {
			if end, ok := digits(tok, 2, class); !ok || end != len(tok) {
				p.fail(invalidValue)
			}
			n, err := strconv.ParseInt(strings.ReplaceAll(tok[2:], "_", ""), base, 64)
			if err != nil {
				p.fail("integer out of range")
			}
			return n
		}
	}
	i := 0
	if i < len(tok) && (tok[i] == '+' || tok[i] == '-') {
		i++
	}
	start := i
	i, ok := digits(tok, i, isDigit)
	if !ok || tok[start] == '0' && i-start > 1 {
		p.fail(invalidValue)
	}
	float := false
	if i < len(tok) && tok[i] == '.' {
		if i, ok = digits(tok, i+1, isDigit); !ok {
			p.fail(invalidValue)
		}
		float = true
	}
	if i < len(tok) && (tok[i] == 'e' || tok[i] == 'E') {
		i++
		if i < len(tok) && (tok[i] == '+' || tok[i] == '-') {
			i++
		}
		if i, ok = digits(tok, i, isDigit); !ok {
			p.fail(invalidValue)
		}
		float = true
	}
	if i != len(tok) {
		p.fail(invalidValue)
	}
	clean := strings.ReplaceAll(tok, "_", "")
	if !float {
		n, err := strconv.ParseInt(clean, 10, 64)
		if err != nil {
			p.fail("integer out of range")
		}
		return n
	}
	f, err := tree.ParseFloat(clean, 64)
	if err != nil {
		p.fail("float out of range")
	}
	return f
}

// isDateTime reports whether tok starts like a date or a time.
func isDateTime(tok string) bool {
	return len(tok) >= 10 && pattern(tok[:10], "dddd-dd-dd") || len(tok) >= 8 && pattern(tok[:8], "dd:dd:dd")
}

// pattern reports whether s matches p, in which d stands for a digit.
func pattern(s, p string) bool {
	if len(s) != len(p) {
		return false
	}
	for i := range len(s) {
		if p[i] == 'd' && !isDigit(s[i]) || p[i] != 'd' && s[i] != p[i] {
			return false
		}
	}
	return true
}

// dateTime parses an offset date-time, a local date-time, a local date or a
// local time.
func (p *parser) dateTime(tok string) tree.Time {
	date, clock := "", tok
	if pattern(tok[:min(10, len(tok))], "dddd-dd-dd") {
		date, clock = tok[:10], tok[10:]
		if clock != "" {
			if c := clock[0]; len(clock) == 1 || (c != 'T' && c != 't' && c != ' ') {
				p.fail("invalid date-time")
			}
			clock = clock[1:]
		}
	}
	var frac, offset string
	if clock != "" {
		if len(clock) < 8 || !pattern(clock[:8], "dd:dd:dd") {
			p.fail("invalid date-time")
		}
		rest := clock[8:]
		if strings.HasPrefix(rest, ".") {
			end, ok := digits(rest, 1, isDigit)
			if !ok || strings.Contains(rest[:end], "_") {
				p.fail("invalid date-time")
			}
			frac, rest = rest[:min(end, 10)], rest[end:] // nanoseconds at most
		}
		switch {
		case rest == "":
		case date != "" && (rest == "Z" || rest == "z"):
			offset = "Z"
		case date != "" && len(rest) == 6 && (rest[0] == '+' || rest[0] == '-') && pattern(rest[1:], "dd:dd"):
			if rest[1:3] > "23" || rest[4:6] > "59" {
				p.fail("invalid date-time")
			}
			offset = rest
		default:
			p.fail("invalid date-time")
		}
		clock = clock[:8]
	}
	var t time.Time
	var err error
	switch {
	case clock == "":
		t, err = time.ParseInLocation("2006-01-02", date, time.Local)
	case date == "":
		t, err = time.ParseInLocation("15:04:05", clock+frac, time.Local)
	case offset == "":
		t, err = time.ParseInLocation("2006-01-02T15:04:05", date+"T"+clock+frac, time.Local)
	default:
		t, err = time.Parse(time.RFC3339Nano, date+"T"+clock+frac+offset)
	}
	if err != nil {
		p.fail("invalid date-time")
	}
	result := tree.Time{Time: t, Local: offset == "", Text: tok}
	if result.Local {
		// ParseInLocation can move a nonexistent wall time across a daylight
		// saving transition. The literal is valid TOML and still fits in any.
		if clock == "" {
			clock = "00:00:00"
		}
		result.Nonexistent = t.Format(time.TimeOnly) != clock || date != "" && t.Format(time.DateOnly) != date
	}
	return result
}

// basicString parses a "..." string with escapes.
func (p *parser) basicString() string {
	p.pos++
	var b strings.Builder
	for {
		switch c := p.peek(); {
		case p.pos == len(p.src) || c == '\n' || c == '\r':
			p.fail("unterminated string")
		case c == '"':
			p.pos++
			return b.String()
		case c == '\\':
			p.escape(&b)
		case isControl(c):
			p.fail("control character in string")
		default:
			b.WriteByte(c)
			p.pos++
		}
	}
}

// literalString parses a '...' string, which has no escapes.
func (p *parser) literalString() string {
	p.pos++
	start := p.pos
	for {
		switch c := p.peek(); {
		case p.pos == len(p.src) || c == '\n' || c == '\r':
			p.fail("unterminated string")
		case c == '\'':
			p.pos++
			return string(p.src[start : p.pos-1])
		case isControl(c):
			p.fail("control character in string")
		}
		p.pos++
	}
}

// multilineString parses a """...""" string with escapes, or a ”'...”'
// string without, when quote is '\”.
func (p *parser) multilineString(quote byte) string {
	delim := strings.Repeat(string(quote), 3)
	p.pos += 3
	p.newline() // a line ending right after the delimiter is trimmed
	var b strings.Builder
	for {
		switch c := p.peek(); {
		case p.pos == len(p.src):
			p.fail("unterminated string")
		case p.at(delim):
			n := 3
			for p.pos+n < len(p.src) && p.src[p.pos+n] == quote {
				n++
			}
			if n > 5 {
				p.fail("too many quotes in a row")
			}
			b.WriteString(strings.Repeat(string(quote), n-3))
			p.pos += n
			return b.String()
		case c == '\\' && quote == '"':
			p.multilineEscape(&b)
		case p.newline():
			b.WriteByte('\n')
		case isControl(c):
			p.fail("control character in string")
		default:
			b.WriteByte(c)
			p.pos++
		}
	}
}

// multilineEscape handles an escape in a multi-line basic string, where a
// backslash at the end of a line trims the line ending and the whitespace
// that follows.
func (p *parser) multilineEscape(b *strings.Builder) {
	i := p.pos + 1
	for i < len(p.src) && (p.src[i] == ' ' || p.src[i] == '\t') {
		i++
	}
	if i < len(p.src) && (p.src[i] == '\n' || p.src[i] == '\r') {
		p.pos = i
		if !p.newline() {
			p.fail("control character in string")
		}
		for {
			p.skipSpace()
			if !p.newline() {
				return
			}
		}
	}
	p.escape(b)
}

func (p *parser) escape(b *strings.Builder) {
	p.pos++ // the backslash
	c := p.peek()
	p.pos++
	switch c {
	case 'b':
		b.WriteByte('\b')
	case 't':
		b.WriteByte('\t')
	case 'n':
		b.WriteByte('\n')
	case 'f':
		b.WriteByte('\f')
	case 'r':
		b.WriteByte('\r')
	case '"':
		b.WriteByte('"')
	case '\\':
		b.WriteByte('\\')
	case 'u', 'U':
		n := 4
		if c == 'U' {
			n = 8
		}
		hex := string(p.src[p.pos:min(p.pos+n, len(p.src))])
		r, err := strconv.ParseUint(hex, 16, 32)
		if len(hex) != n || err != nil || !utf8.ValidRune(rune(r)) {
			p.fail("invalid Unicode escape in string")
		}
		b.WriteRune(rune(r))
		p.pos += n
	default:
		p.fail(`invalid escape in string; write a backslash as \\, or use single quotes`)
	}
}

// nest enters an array or inline table, which value parses recursively.
func (p *parser) nest() {
	if p.depth++; p.depth > limit.MaxDepth {
		p.fail("nesting exceeds %d levels", limit.MaxDepth)
	}
}

// array parses [ ... ], which may span lines.
func (p *parser) array() *tree.Node {
	p.nest()
	defer func() { p.depth-- }()
	n := &tree.Node{Kind: tree.List, Line: p.line}
	p.defs[n] = closed
	p.pos++
	for {
		p.skipBlank()
		if p.peek() == ']' {
			p.pos++
			return n
		}
		n.Items = append(n.Items, p.value())
		p.skipBlank()
		switch p.peek() {
		case ',':
			p.pos++
		case ']':
			p.pos++
			return n
		default:
			p.fail("expected , or ] in the array")
		}
	}
}

// inlineTable parses { ... } on one line. The table is complete: the rest
// of the document cannot add to it.
func (p *parser) inlineTable() *tree.Node {
	p.nest()
	defer func() { p.depth-- }()
	t := tree.NewMap(p.line)
	p.pos++
	p.skipSpace()
	if p.peek() == '}' {
		p.pos++
		p.close(t)
		return t
	}
	for {
		p.keyValue(t)
		p.skipSpace()
		switch p.peek() {
		case ',':
			p.pos++
		case '}':
			p.pos++
			p.close(t)
			return t
		default:
			p.fail("expected , or } in the inline table")
		}
	}
}

// close marks t and the tables its dotted keys defined as complete. Nested
// inline tables are already closed, so the recursion follows key parts only.
func (p *parser) close(t *tree.Node) {
	p.defs[t] = closed
	for _, k := range t.Keys {
		if child := t.Fields[k]; child.Kind == tree.Map && p.defs[child] != closed {
			p.close(child)
		}
	}
}
