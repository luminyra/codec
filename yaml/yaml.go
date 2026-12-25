// Package yaml encodes and strictly decodes YAML configuration files.
//
// [Unmarshal] reads the part of YAML 1.2 that configuration files use, and
// rejects the rest with an error rather than guessing. A key that matches no
// field is an error, so a misspelled key fails at startup instead of being
// ignored. Its signature fits github.com/luminyra/conf:
//
//	conf.File("app.yaml", yaml.Unmarshal)
//
// [Marshal] writes the same configuration types as indented YAML, preserving
// the distinction between strings and other scalar types.
//
// # Supported YAML
//
//   - One document, optionally between --- and ... markers on their own lines.
//   - Block mappings and sequences, indented with spaces, including
//     sequences at the same indentation as their key and compact mappings
//     in sequence items ("- name: a").
//   - Flow sequences and mappings, [a, b] and {a: 1}, which may span lines.
//     Write mappings inside sequences with braces. Each mapping entry needs
//     a colon on the same line as its key.
//   - Plain, 'single-quoted' and "double-quoted" scalars on one line, with
//     the YAML escapes in double quotes.
//   - Literal (|) and folded (>) block scalars, with chomping (- or +) and
//     indentation indicators.
//   - Comments, and ~, null or an empty value for null.
//
// Anchors and aliases, tags, merge keys (<<), complex keys (?), directives,
// multiple documents, tabs in indentation, and quoted or plain scalars that
// span lines are errors. Use a block scalar for multi-line text.
package yaml

import (
	"errors"
	"fmt"
	"math"
	"strconv"
	"strings"
	"unicode/utf8"

	"github.com/luminyra/codec/internal/format"
	"github.com/luminyra/codec/internal/limit"
	"github.com/luminyra/codec/internal/tree"
)

// Unmarshal decodes the YAML document data into the value v points to.
//
// A mapping is stored in a struct, matching keys to the fields named by their
// yaml tags, or by their Go names, exactly; a key that matches no field is an
// error. An embedded struct without a name in its tag has its fields
// promoted. A mapping is also stored in a map with string keys, a sequence in
// a slice or an array of matching length, and any value in an any.
//
// A plain scalar is parsed according to the field it is stored in, with the
// rules github.com/luminyra/conf applies to environment variables: a type
// that implements [encoding.TextUnmarshaler], a [time.Duration] such as 30s,
// a string, a bool as [strconv.ParseBool] reads it, or a decimal number. A
// quoted scalar is a string and only goes to a field that takes a string. In
// an any, a plain scalar is resolved by the YAML 1.2 core schema: null, bool,
// int64 (or uint64 above the signed range), float64 or string. A null sets
// the zero value. A numeric scalar outside the destination range is an error.
//
// Fields that data does not mention keep their values: maps are merged and
// sequences replace slices. Unmarshal reports a syntax error with its line,
// or every value that does not fit, each with its line and key. An error names
// keys and never quotes a value, which may be a password; only the error of a
// type's own UnmarshalText method is passed on as it is. Mappings and sequences
// nest up to 512 levels.
func Unmarshal(data []byte, v any) error {
	root, err := parse(data)
	if err == nil {
		err = tree.Decode(root, v, "yaml", resolve, len(data))
	}
	if err != nil {
		return format.Malformed(fmt.Errorf("yaml: %w", err))
	}
	return nil
}

// line is one physical line of the document.
type line struct {
	num    int    // line number, from 1
	start  int    // offset of text in the document
	indent int    // leading spaces
	text   string // the line after its indentation, without the line ending
}

// blank reports whether l holds no content: nothing, or a comment.
func (l line) blank() bool {
	text := strings.TrimLeft(l.text, " \t")
	return text == "" || text[0] == '#'
}

type parser struct {
	src   string
	lines []line
	i     int // the current line
	depth int // open collections
}

// nest enters a collection at line num and returns the function that
// leaves it. Compact sequences such as "- - - a" nest two bytes per level,
// so a small document could otherwise exhaust the stack. As in decoding, the
// root collection is level 0.
func nest(depth *int, num int) func() {
	if *depth > limit.MaxDepth {
		fail(num, "nesting exceeds %d levels", limit.MaxDepth)
	}
	*depth++
	return func() { *depth-- }
}

// syntaxError is raised with panic inside the parser and returned by parse.
type syntaxError struct{ err error }

func fail(num int, format string, args ...any) {
	panic(syntaxError{fmt.Errorf("line %d: %s", num, fmt.Sprintf(format, args...))})
}

func parse(data []byte) (root *tree.Node, err error) {
	if !utf8.Valid(data) {
		return nil, errors.New("document is not valid UTF-8")
	}
	defer func() {
		if r := recover(); r != nil {
			e, ok := r.(syntaxError)
			if !ok {
				panic(r)
			}
			root, err = nil, e.err
		}
	}()
	src := strings.TrimPrefix(string(data), "\ufeff")
	if strings.ContainsRune(src, '\r') {
		src = strings.ReplaceAll(strings.ReplaceAll(src, "\r\n", "\n"), "\r", "\n")
	}
	p := &parser{src: src}
	p.split()
	return p.document(), nil
}

// split cuts the document into lines.
func (p *parser) split() {
	start := 0
	for num := 1; start < len(p.src); num++ {
		end := strings.IndexByte(p.src[start:], '\n')
		if end < 0 {
			end = len(p.src) - start
		}
		raw := p.src[start : start+end]
		for _, r := range raw {
			if r < 0x20 && r != '\t' || r >= 0x7f && r <= 0x9f && r != 0x85 || r == 0xfffe || r == 0xffff {
				fail(num, "invalid YAML character %U", r)
			}
		}
		text := strings.TrimLeft(raw, " ")
		indent := len(raw) - len(text)
		p.lines = append(p.lines, line{num: num, start: start + indent, indent: indent, text: text})
		start += end + 1
	}
}

// skipBlank moves past blank and comment lines.
func (p *parser) skipBlank() {
	for p.i < len(p.lines) {
		l := p.lines[p.i]
		if !l.blank() {
			if l.text[0] == '\t' {
				fail(l.num, "tabs are not allowed in indentation")
			}
			return
		}
		p.i++
	}
}

// next returns the next line with content, and whether there is one before
// the end of the document.
func (p *parser) next() (line, bool) {
	p.skipBlank()
	if p.i == len(p.lines) || p.marker() != "" {
		return line{}, false
	}
	return p.lines[p.i], true
}

// marker returns "---" or "..." if the current line is a document marker.
func (p *parser) marker() string {
	l := p.lines[p.i]
	for _, m := range []string{"---", "..."} {
		if l.indent == 0 && (l.text == m || strings.HasPrefix(l.text, m+" ") || strings.HasPrefix(l.text, m+"\t")) {
			return m
		}
	}
	return ""
}

func (p *parser) document() *tree.Node {
	p.skipBlank()
	if p.i < len(p.lines) && strings.HasPrefix(p.lines[p.i].text, "%") {
		fail(p.lines[p.i].num, "directives are not supported")
	}
	if p.i < len(p.lines) && p.marker() == "---" {
		l := p.lines[p.i]
		if !commentOrEnd(l.text[3:]) {
			fail(l.num, "content after --- is not supported")
		}
		p.i++
	}
	root := &tree.Node{Kind: tree.Null, Line: 1}
	if _, ok := p.next(); ok {
		root = p.node(-1)
	}
	p.skipBlank()
	if p.i < len(p.lines) && p.marker() == "..." {
		l := p.lines[p.i]
		if !commentOrEnd(l.text[3:]) {
			fail(l.num, "unexpected content after ...")
		}
		p.i++
		p.skipBlank()
	}
	if p.i < len(p.lines) {
		l := p.lines[p.i]
		if p.marker() != "" {
			fail(l.num, "multiple documents are not supported")
		}
		fail(l.num, "unexpected indentation")
	}
	return root
}

// node parses the node on the current line. The outermost document has
// parentIndent -1, so its flow collection can continue in the first column.
func (p *parser) node(parentIndent int) *tree.Node {
	l := p.lines[p.i]
	switch {
	case isItem(l.text):
		return p.sequence(l.indent)
	case isKey(l.text):
		return p.mapping(l.indent)
	case l.text[0] == '[' || l.text[0] == '{':
		return p.flow(l, l.start, parentIndent)
	}
	return p.value(l, l.text, l.indent, false)
}

// isItem reports whether text starts a block sequence item.
func isItem(text string) bool {
	return text == "-" || strings.HasPrefix(text, "- ") || strings.HasPrefix(text, "-\t")
}

func (p *parser) sequence(indent int) *tree.Node {
	defer nest(&p.depth, p.lines[p.i].num)()
	seq := &tree.Node{Kind: tree.List, Line: p.lines[p.i].num}
	for {
		l, ok := p.next()
		if !ok || l.indent < indent || l.indent == indent && !isItem(l.text) {
			return seq
		}
		if l.indent > indent {
			fail(l.num, "unexpected indentation")
		}
		rest := l.text[1:]
		content := strings.TrimLeft(rest, " \t")
		offset := 1 + len(rest) - len(content)
		var item *tree.Node
		if isItem(content) || isKey(content) {
			// A compact collection: continue as if the item started on its
			// own line, indented to where its content starts.
			if strings.ContainsRune(rest[:offset-1], '\t') {
				fail(l.num, "tabs are not allowed in indentation")
			}
			p.lines[p.i] = line{num: l.num, start: l.start + offset, indent: indent + offset, text: content}
			item = p.node(indent)
		} else {
			item = p.value(l, rest, indent, false)
		}
		seq.Items = append(seq.Items, item)
	}
}

func (p *parser) mapping(indent int) *tree.Node {
	defer nest(&p.depth, p.lines[p.i].num)()
	m := tree.NewMap(p.lines[p.i].num)
	for {
		l, ok := p.next()
		if !ok || l.indent < indent {
			return m
		}
		switch {
		case l.indent > indent:
			fail(l.num, "unexpected indentation")
		case isItem(l.text):
			fail(l.num, "expected a key, found a sequence item")
		}
		key, rest := splitKey(l)
		if _, dup := m.Fields[key]; dup {
			fail(l.num, "key %q is defined twice", key)
		}
		m.Set(key, p.value(l, rest, indent, true))
	}
}

// isKey reports whether text starts a mapping entry, "key: value".
func isKey(text string) bool {
	if text == "" || strings.ContainsRune("[{#", rune(text[0])) {
		return false
	}
	if text[0] == '"' || text[0] == '\'' {
		end := quoteEnd(text)
		return end > 0 && isColon(strings.TrimLeft(text[end:], " \t"))
	}
	if strings.HasPrefix(text, "? ") || text == "?" {
		return true // a complex key: rejected by splitKey
	}
	i := colon(text)
	return i >= 0
}

// colon returns the index of the ": " that ends a plain key, or -1.
func colon(text string) int {
	for i := 0; i < len(text); i++ {
		switch {
		case (text[i] == '#') && i > 0 && (text[i-1] == ' ' || text[i-1] == '\t'):
			return -1
		case text[i] == ':' && isColon(text[i:]):
			return i
		}
	}
	return -1
}

// isColon reports whether s starts with a mapping colon: ':' followed by
// whitespace or the end of the line.
func isColon(s string) bool {
	return s == ":" || strings.HasPrefix(s, ": ") || strings.HasPrefix(s, ":\t")
}

// quoteEnd returns the index just after the quoted scalar text starts with,
// or -1 if it does not end on this line.
func quoteEnd(text string) int {
	q := text[0]
	for i := 1; i < len(text); i++ {
		switch {
		case q == '"' && text[i] == '\\':
			i++
		case q == '\'' && text[i] == '\'' && i+1 < len(text) && text[i+1] == '\'':
			i++
		case text[i] == q:
			return i + 1
		}
	}
	return -1
}

// splitKey splits a mapping entry into its key and the text after the colon.
func splitKey(l line) (key, rest string) {
	text := l.text
	switch {
	case text == "?" || strings.HasPrefix(text, "? ") || strings.HasPrefix(text, "?\t"):
		fail(l.num, "complex keys (?) are not supported")
	case text[0] == '"' || text[0] == '\'':
		end := quoteEnd(text)
		if end < 0 || !isColon(strings.TrimLeft(text[end:], " \t")) {
			fail(l.num, "expected a quoted key followed by :")
		}
		key = unquote(l.num, text[:end])
		rest = strings.TrimLeft(text[end:], " \t")
		checkKeyLength(l.num, text[:len(text)-len(rest)])
		return key, rest[1:]
	}
	i := colon(text)
	if i <= 0 {
		fail(l.num, "expected a key followed by :")
	}
	checkKeyLength(l.num, text[:i])
	key = strings.TrimRight(text[:i], " \t")
	checkPlain(l.num, key, true)
	return key, text[i+1:]
}

// YAML limits lookahead from the start of an implicit key to its colon to
// 1024 Unicode characters, including quotes, escapes and separating spaces.
func checkKeyLength(num int, raw string) {
	if utf8.RuneCountInString(raw) > maxKeyChars {
		fail(num, "mapping key exceeds %d characters", maxKeyChars)
	}
}

const maxKeyChars = 1024

// value parses the value that follows a key or a sequence dash on line l.
// text is what follows on the line; indent is the indentation of the key or
// the dash. A mapping value may be a sequence at the key's own indentation.
func (p *parser) value(l line, text string, indent int, inMapping bool) *tree.Node {
	trimmed := strings.TrimLeft(text, " \t")
	if trimmed == "" || trimmed[0] == '#' {
		p.i++
		next, ok := p.next()
		switch {
		case ok && next.indent > indent:
			return p.node(indent)
		case ok && inMapping && next.indent == indent && isItem(next.text):
			return p.sequence(indent)
		}
		return &tree.Node{Kind: tree.Null, Line: l.num}
	}
	start := l.start + len(l.text) - len(trimmed)
	switch trimmed[0] {
	case '|', '>':
		return p.blockScalar(l, trimmed, indent)
	case '[', '{':
		return p.flow(l, start, indent)
	}
	var n *tree.Node
	if trimmed[0] == '"' || trimmed[0] == '\'' {
		end := quoteEnd(trimmed)
		if end < 0 {
			fail(l.num, "quoted strings that span lines are not supported; use | or >")
		}
		n = &tree.Node{Kind: tree.Scalar, Line: l.num, Value: unquote(l.num, trimmed[:end]), Quoted: true}
		if !commentOrEnd(trimmed[end:]) {
			fail(l.num, "unexpected text after a quoted string")
		}
	} else {
		n = plain(l.num, trimmed)
	}
	p.i++
	if next, ok := p.next(); ok && next.indent > indent {
		fail(next.num, "plain or quoted strings that span lines are not supported; use | or >")
	}
	return n
}

// plain parses a plain scalar in block context.
func plain(num int, text string) *tree.Node {
	if i := strings.Index(text, " #"); i >= 0 {
		text = text[:i]
	}
	if i := strings.Index(text, "\t#"); i >= 0 {
		text = text[:i]
	}
	text = strings.TrimRight(text, " \t")
	checkPlain(num, text, false)
	if colon(text) >= 0 {
		fail(num, "a mapping value is not allowed here; quote the string")
	}
	return scalarNode(num, text)
}

// commentOrEnd reports whether only whitespace and an optional separated
// comment follow a completed token.
func commentOrEnd(rest string) bool {
	tail := strings.TrimLeft(rest, " \t")
	return tail == "" || len(tail) < len(rest) && tail[0] == '#'
}

func checkPlain(num int, text string, key bool) {
	switch text[0] {
	case '&', '*', '!':
		fail(num, "anchors, aliases and tags are not supported")
	case '?':
		if text == "?" || text[1] == ' ' || text[1] == '\t' {
			fail(num, "complex keys (?) are not supported")
		}
	case '|', '>', '[', ']', '{', '}', ',', '#', '%', '@', '`':
		fail(num, "a plain string cannot start with a reserved character; quote the string")
	case '-':
		if isItem(text) {
			fail(num, "a plain string cannot start with a sequence indicator")
		}
	}
	if key && text == "<<" {
		fail(num, "merge keys (<<) are not supported")
	}
}

// scalarNode returns a plain scalar, or a null for ~, null or nothing.
func scalarNode(num int, text string) *tree.Node {
	switch text {
	case "", "~", "null", "Null", "NULL":
		return &tree.Node{Kind: tree.Null, Line: num}
	}
	return &tree.Node{Kind: tree.Scalar, Line: num, Value: text}
}

// blockScalar parses a literal (|) or folded (>) block scalar whose header is
// on line l, inside a node at indent.
func (p *parser) blockScalar(l line, header string, indent int) *tree.Node {
	folded := header[0] == '>'
	chomp, explicit := byte(0), 0
	h := header[1:]
	for range 2 {
		switch {
		case h != "" && (h[0] == '-' || h[0] == '+') && chomp == 0:
			chomp, h = h[0], h[1:]
		case h != "" && '1' <= h[0] && h[0] <= '9' && explicit == 0:
			explicit, h = int(h[0]-'0'), h[1:]
		}
	}
	if !commentOrEnd(h) {
		fail(l.num, "unexpected text after | or >; start the text on the next line")
	}
	p.i++
	contentIndent := indent + explicit
	if explicit == 0 {
		// The first non-empty line sets indentation; leading empty lines
		// may not contain more spaces than it.
		contentIndent = indent + 1
		widest := l
		for i := p.i; i < len(p.lines); i++ {
			c := p.lines[i]
			if c.text != "" {
				if c.indent > indent {
					if widest.indent > c.indent {
						fail(widest.num, "leading empty line is more indented than the block scalar")
					}
					contentIndent = c.indent
				}
				break
			}
			if c.indent > widest.indent {
				widest = c
				contentIndent = max(contentIndent, c.indent)
			}
		}
	}
	var lines []string
	for ; p.i < len(p.lines); p.i++ {
		c := p.lines[p.i]
		if c.text != "" && c.indent < contentIndent {
			if c.text[0] == '\t' {
				fail(c.num, "tabs are not allowed in indentation")
			}
			break
		}
		lines = append(lines, strings.Repeat(" ", max(0, c.indent-contentIndent))+c.text)
	}
	// Count only physical line breaks; the last line may end at EOF.
	tail := len(lines)
	for len(lines) > 0 && lines[len(lines)-1] == "" {
		lines = lines[:len(lines)-1]
	}
	breaks := tail - len(lines)
	if len(lines) > 0 {
		breaks++
	}
	if tail > 0 && p.i == len(p.lines) && !strings.HasSuffix(p.src, "\n") {
		breaks--
	}
	var b strings.Builder
	if folded {
		fold(&b, lines)
	} else {
		b.WriteString(strings.Join(lines, "\n"))
	}
	switch {
	case chomp == '+':
		b.WriteString(strings.Repeat("\n", breaks))
	case chomp == 0 && breaks > 0 && len(lines) > 0:
		b.WriteByte('\n')
	}
	return &tree.Node{Kind: tree.Scalar, Line: l.num, Value: b.String(), Quoted: true}
}

// fold joins the lines of a folded block scalar: a line break between two
// lines of text becomes a space, empty lines become line breaks, and lines
// that are more indented keep their line breaks.
func fold(b *strings.Builder, lines []string) {
	empty := 0
	prev := -1 // the last line with text
	for i, l := range lines {
		if l == "" {
			empty++
			continue
		}
		if prev >= 0 {
			normal := !moreIndented(lines[prev]) && !moreIndented(l)
			switch {
			case normal && empty == 0:
				b.WriteByte(' ')
			case normal:
				b.WriteString(strings.Repeat("\n", empty))
			default:
				b.WriteString(strings.Repeat("\n", empty+1))
			}
		} else {
			b.WriteString(strings.Repeat("\n", empty))
		}
		b.WriteString(l)
		empty, prev = 0, i
	}
}

func moreIndented(s string) bool { return s[0] == ' ' || s[0] == '\t' }

// flow parses a flow collection that starts at offset start, on line l, and
// may continue on the following lines.
func (p *parser) flow(l line, start, parentIndent int) *tree.Node {
	f := &flowParser{src: p.src, pos: start, line: l.num, depth: p.depth}
	n := f.value()
	f.space()
	if f.pos < len(f.src) && f.src[f.pos] != '\n' {
		fail(f.line, "unexpected text after a flow collection")
	}
	p.i++
	for p.i < len(p.lines) && p.lines[p.i].num <= f.line {
		c := p.lines[p.i]
		if p.marker() != "" {
			fail(c.num, "document marker inside a flow collection")
		}
		if !c.blank() && c.indent <= parentIndent {
			// The final delimiter can align with the enclosing block.
			closing := c.num == f.line && (c.text[0] == ']' || c.text[0] == '}')
			if c.indent < parentIndent || !closing {
				fail(c.num, "flow collection must be indented inside its block")
			}
		}
		p.i++
	}
	return n
}

// flowParser reads flow collections, [a, b] and {a: 1}, across lines.
type flowParser struct {
	src   string
	pos   int
	line  int
	depth int // open collections, including the enclosing block ones
}

func (f *flowParser) peek() byte {
	if f.pos < len(f.src) {
		return f.src[f.pos]
	}
	return 0
}

// space skips spaces and tabs, and a comment, on the current line.
func (f *flowParser) space() {
	for f.peek() == ' ' || f.peek() == '\t' {
		f.pos++
	}
	if f.peek() == '#' && (f.pos == 0 || strings.ContainsRune(" \t\n", rune(f.src[f.pos-1]))) {
		for f.pos < len(f.src) && f.src[f.pos] != '\n' {
			f.pos++
		}
	}
}

// blank skips whitespace, comments and line breaks.
func (f *flowParser) blank() {
	for {
		f.space()
		if f.peek() != '\n' {
			return
		}
		f.pos++
		f.line++
	}
}

func (f *flowParser) value() *tree.Node {
	f.blank()
	num := f.line
	switch c := f.peek(); c {
	case '[':
		defer nest(&f.depth, num)()
		f.pos++
		seq := &tree.Node{Kind: tree.List, Line: num}
		for {
			f.blank()
			if f.peek() == ']' {
				f.pos++
				return seq
			}
			seq.Items = append(seq.Items, f.value())
			if !f.separator(']') {
				return seq
			}
		}
	case '{':
		defer nest(&f.depth, num)()
		f.pos++
		m := tree.NewMap(num)
		for {
			f.blank()
			if f.peek() == '}' {
				f.pos++
				return m
			}
			start := f.pos
			kn := f.scalar(true)
			key := kn.Value.(string)
			f.space()
			if f.peek() != ':' {
				fail(f.line, "expected : after the key in a flow mapping")
			}
			checkKeyLength(f.line, f.src[start:f.pos])
			f.pos++
			if _, dup := m.Fields[key]; dup {
				fail(f.line, "key %q is defined twice", key)
			}
			f.blank()
			var v *tree.Node
			if c := f.peek(); c == ',' || c == '}' {
				v = &tree.Node{Kind: tree.Null, Line: f.line}
			} else {
				v = f.value()
			}
			m.Set(key, v)
			if !f.separator('}') {
				return m
			}
		}
	case 0:
		fail(num, "unterminated flow collection")
	}
	return f.scalar(false)
}

// separator consumes a comma, reporting true, or the closing bracket,
// reporting false.
func (f *flowParser) separator(closing byte) bool {
	f.blank()
	switch f.peek() {
	case ',':
		f.pos++
		return true
	case closing:
		f.pos++
		return false
	}
	fail(f.line, "expected , or %c in a flow collection", closing)
	return false
}

// scalar reads a quoted or plain scalar inside a flow collection. A key
// ends at a colon.
func (f *flowParser) scalar(key bool) *tree.Node {
	num := f.line
	// rest runs to the end of the document, not the line: cutting it at the
	// line end first would rescan a long single-line flow collection for
	// every scalar in it. The scans below stop at the line end themselves.
	rest := f.src[f.pos:]
	if rest != "" && (rest[0] == '"' || rest[0] == '\'') {
		end := quoteEnd(rest)
		if end < 0 || strings.IndexByte(rest[:end], '\n') >= 0 {
			fail(num, "quoted strings that span lines are not supported")
		}
		f.pos += end
		return &tree.Node{Kind: tree.Scalar, Line: num, Value: unquote(num, rest[:end]), Quoted: true}
	}
	end := 0
	for end < len(rest) {
		c := rest[end]
		if strings.IndexByte(",[]{}\n", c) >= 0 ||
			c == '#' && end > 0 && (rest[end-1] == ' ' || rest[end-1] == '\t') ||
			c == ':' && (end+1 == len(rest) || strings.IndexByte(" \t\n,[]{}", rest[end+1]) >= 0) {
			break
		}
		end++
	}
	text := strings.TrimRight(rest[:end], " \t\r")
	if text == "" {
		fail(num, "expected a value in a flow collection")
	}
	checkPlain(num, text, key)
	f.pos += end
	if key {
		return &tree.Node{Kind: tree.Scalar, Line: num, Value: text}
	}
	return scalarNode(num, text)
}

// unquote returns the value of a 'single-quoted' or "double-quoted" scalar.
func unquote(num int, s string) string {
	if s[0] == '\'' {
		return strings.ReplaceAll(s[1:len(s)-1], "''", "'")
	}
	var b strings.Builder
	s = s[1 : len(s)-1]
	for i := 0; i < len(s); i++ {
		if s[i] != '\\' {
			b.WriteByte(s[i])
			continue
		}
		i++
		if i == len(s) {
			fail(num, "invalid escape at the end of a string")
		}
		switch c := s[i]; c {
		case '0':
			b.WriteByte(0)
		case 'a':
			b.WriteByte('\a')
		case 'b':
			b.WriteByte('\b')
		case 't', '\t':
			b.WriteByte('\t')
		case 'n':
			b.WriteByte('\n')
		case 'v':
			b.WriteByte('\v')
		case 'f':
			b.WriteByte('\f')
		case 'r':
			b.WriteByte('\r')
		case 'e':
			b.WriteByte(0x1b)
		case ' ', '"', '/', '\\':
			b.WriteByte(c)
		case 'N':
			b.WriteRune('\u0085')
		case '_':
			b.WriteRune('\u00a0')
		case 'L':
			b.WriteRune('\u2028')
		case 'P':
			b.WriteRune('\u2029')
		case 'x', 'u', 'U':
			n := map[byte]int{'x': 2, 'u': 4, 'U': 8}[c]
			hex := s[i+1 : min(i+1+n, len(s))]
			r, err := strconv.ParseUint(hex, 16, 32)
			if len(hex) != n || err != nil || !utf8.ValidRune(rune(r)) {
				fail(num, "invalid Unicode escape in string")
			}
			b.WriteRune(rune(r))
			i += n
		default:
			fail(num, `invalid escape in string; write a backslash as \\, or use single quotes`)
		}
	}
	return b.String()
}

// resolve returns the value of a plain scalar stored in an any, by the YAML
// 1.2 core schema.
func resolve(s string) (any, error) {
	switch s {
	case "true", "True", "TRUE":
		return true, nil
	case "false", "False", "FALSE":
		return false, nil
	case ".inf", ".Inf", ".INF", "+.inf", "+.Inf", "+.INF":
		return math.Inf(1), nil
	case "-.inf", "-.Inf", "-.INF":
		return math.Inf(-1), nil
	case ".nan", ".NaN", ".NAN":
		return math.NaN(), nil
	}
	base, digits, alphabet := 10, s, "0123456789"
	switch {
	case strings.HasPrefix(s, "0o"):
		base, digits, alphabet = 8, s[2:], "01234567"
	case strings.HasPrefix(s, "0x"):
		base, digits, alphabet = 16, s[2:], "0123456789abcdefABCDEF"
	case strings.ContainsAny(s, ".eE") && strings.Trim(s, "0123456789+-.eE") == "":
		f, err := tree.ParseFloat(s, 64)
		if err == nil {
			return f, nil
		}
		if errors.Is(err, strconv.ErrRange) {
			return nil, errors.New("float out of range")
		}
		return s, nil
	case s != "" && (s[0] == '+' || s[0] == '-'):
		digits = s[1:]
	}
	if digits == "" || strings.Trim(digits, alphabet) != "" {
		return s, nil
	}
	if s[0] == '-' {
		if n, err := strconv.ParseInt(s, 10, 64); err == nil {
			return n, nil
		}
	} else if n, err := strconv.ParseUint(digits, base, 64); err == nil {
		if n <= math.MaxInt64 {
			return int64(n), nil
		}
		return n, nil
	}
	return nil, errors.New("integer out of range")
}
