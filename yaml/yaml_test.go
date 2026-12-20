package yaml

import (
	"errors"
	"fmt"
	"math"
	"net/netip"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/luminyra/codec"
	"github.com/luminyra/codec/internal/limit"
)

func TestValues(t *testing.T) {
	tests := []struct {
		doc  string
		want any
	}{
		{"", nil},
		{"\ufeff--- # document\r\n  \r\n... # end\r\n", nil},
		{"# just a comment", nil},
		{"~", nil},
		{"Null", nil},
		{"true", true},
		{"FALSE", false},
		{"yes", "yes"},
		{"0012", int64(12)},
		{"08", int64(8)},
		{"+42", int64(42)},
		{"-12", int64(-12)},
		{"0o10", int64(8)},
		{"0xFf", int64(255)},
		{"+18446744073709551615", uint64(math.MaxUint64)},
		{"0xffffffffffffffff", uint64(math.MaxUint64)},
		{"0o9", "0o9"},
		{"0x", "0x"},
		{"1_000", "1_000"},
		{"1.0", 1.0},
		{".5", 0.5},
		{"-2e-3", -0.002},
		{"+.Inf", math.Inf(1)},
		{"-.INF", math.Inf(-1)},
		{"--1", "--1"},
		{"1e", "1e"},
		{"184467440737095516160bad", "184467440737095516160bad"},
		{"0xfffffffffffffffffz", "0xfffffffffffffffffz"},
		{"-0e-9999", math.Copysign(0, -1)},
		{"5e-324", math.SmallestNonzeroFloat64},
		{"2026-12-03", "2026-12-03"},
		{"http://example.com/x#y\t# comment: ignored", "http://example.com/x#y"},
		{"'it''s # text'", "it's # text"},
		{`"plain \"word\""`, `plain "word"`},
		{`"\0\a\b\t\n\v\f\r\e\ \"\/\\\N\_\L\P\x41\u00e9\U0001f600"`,
			"\x00\a\b\t\n\v\f\r\x1b \"/\\\u0085\u00a0\u2028\u2029Aé😀"},
		{"'01'", "01"},
		{"\"null\"", "null"},
		{"[]", []any{}},
		{"{}", map[string]any{}},
		{"[a, b,]", []any{"a", "b"}},
		{"[http://example.com, x#tag]", []any{"http://example.com", "x#tag"}},
		{"[\na,\nb\n]", []any{"a", "b"}},
		{"key:\n  [\n one,\n# note\n two\n]", map[string]any{"key": []any{"one", "two"}}},
		{"-\tscalar", []any{"scalar"}},
		{"{empty: , last:}", map[string]any{"empty": nil, "last": nil}},
		{"{\r\n  \"name\": 'a', # next\r\n  items: [one, two,],\r\n} # done",
			map[string]any{"name": "a", "items": []any{"one", "two"}}},
		{"- - red\n  - green\n- - blue", []any{[]any{"red", "green"}, []any{"blue"}}},
		{"- # empty\n-\n  key: value", []any{nil, map[string]any{"key": "value"}}},
		{"- |+\n   ", []any{""}},
		{"'quoted: key' : value\nempty:\nnext: # comment", map[string]any{
			"quoted: key": "value", "empty": nil, "next": nil,
		}},
		{"'-': x\n'<<': text", map[string]any{"-": "x", "<<": "text"}},
		{"-offset: a\r?query: b", map[string]any{"-offset": "a", "?query": "b"}},
		{"{'<<': text, '*literal': ok}", map[string]any{"<<": "text", "*literal": "ok"}},
	}
	for _, tt := range tests {
		t.Run(tt.doc, func(t *testing.T) {
			var got any
			if err := Unmarshal([]byte(tt.doc), &got); err != nil {
				t.Fatal(err)
			}
			if !reflect.DeepEqual(got, tt.want) {
				t.Errorf("got %#v (%T), want %#v (%T)", got, got, tt.want, tt.want)
			}
		})
	}
	var nan any
	if err := Unmarshal([]byte(".NaN"), &nan); err != nil {
		t.Fatal(err)
	}
	if f, ok := nan.(float64); !ok || !math.IsNaN(f) {
		t.Errorf("got %#v, want NaN", nan)
	}
}

func TestBlockScalars(t *testing.T) {
	tests := []struct{ doc, want string }{
		{"v: |\n  first\n  # literal text\n", "first\n# literal text\n"},
		{"v: |\n  first", "first"},
		{"v: |\n  first\n   ", "first\n "},
		{"v: >\n  first\n   \n  last\n", "first\n \nlast\n"},
		{"v: |-\n  first\n  second\n\n", "first\nsecond"},
		{"v: |+\n  first\n\n", "first\n\n"},
		{"v: |+\n\n", "\n"},
		{"v: |2- # two spaces of indentation\n    text\n", "  text"},
		{"v: |2-\n  \tindented\n   \n  tail", "\tindented\n \ntail"},
		{"v: |-2\n  a\n    b\n", "a\n  b"},
		{"v: >\n  first\n  second\n\n  paragraph\n", "first second\nparagraph\n"},
		{"v: >-\n\n  first\n    code\n\n  next", "\nfirst\n  code\n\nnext"},
		{"v: |+\n  one\n\nnext: ok", "one\n\n"},
		{"v: |\nnext: ok", ""},
	}
	for _, tt := range tests {
		t.Run(tt.doc, func(t *testing.T) {
			var got map[string]string
			if err := Unmarshal([]byte(tt.doc), &got); err != nil {
				t.Fatal(err)
			}
			if got["v"] != tt.want {
				t.Errorf("v = %q, want %q", got["v"], tt.want)
			}
			if strings.Contains(tt.doc, "next: ok") && got["next"] != "ok" {
				t.Errorf("following key was lost: %#v", got)
			}
		})
	}
}

func TestConfig(t *testing.T) {
	type Limits struct {
		Timeout time.Duration `yaml:"timeout"`
		Retries uint8         `yaml:"retries"`
	}
	type endpoint struct {
		Addr   netip.Addr `yaml:"addr"`
		Weight float32    `yaml:"weight"`
	}
	type config struct {
		Limits
		Name      string
		Ports     []int16           `yaml:"ports"`
		Labels    map[string]string `yaml:"labels"`
		Endpoints []*endpoint       `yaml:"endpoints"`
		Optional  *int              `yaml:"optional"`
		Enabled   bool              `yaml:"enabled"`
		Secret    []byte            `yaml:"secret"`
	}
	cfg := config{
		Retries: 3, Name: "initial", Ports: []int16{42},
		Labels: map[string]string{"keep": "yes", "update": "old"}, Optional: new(int),
	}
	doc := `---
Name: true
timeout: '90s'
ports:
- 007
- -42
labels:
  update: new
endpoints:
  - addr: 192.0.2.1
    weight: 1.5
  - addr: '2001:db8::1'
optional: null
enabled: 1
secret: "content"
...
`
	if err := Unmarshal([]byte(doc), &cfg); err != nil {
		t.Fatal(err)
	}
	want := config{
		Timeout: 90 * time.Second, Retries: 3, Name: "true", Ports: []int16{7, -42},
		Labels: map[string]string{"keep": "yes", "update": "new"}, Enabled: true, Secret: []byte("content"),
		Endpoints: []*endpoint{
			{Addr: netip.MustParseAddr("192.0.2.1"), Weight: 1.5},
			{Addr: netip.MustParseAddr("2001:db8::1")},
		},
	}
	if !reflect.DeepEqual(cfg, want) {
		t.Errorf("got  %+v\nwant %+v", cfg, want)
	}
}

func TestSyntaxErrors(t *testing.T) {
	tests := []struct {
		name, doc string
		line      int
	}{
		{"directive", "%YAML 1.2\n---\na", 1},
		{"start marker content", "--- value", 1},
		{"end marker content", "ok\n... discarded", 2},
		{"multiple documents", "---\nx\n...\n---\ny", 4},
		{"content after end", "x\n...\ny", 3},
		{"tab indentation", "a:\n\tb: c", 2},
		{"block scalar tab indentation", "v: |\n\t\nother: ok", 2},
		{"compact sequence tab indentation", "-\t- item", 1},
		{"compact mapping tab indentation", "- \tkey: value", 1},
		{"raw control character", "a: value\n# \x00", 2},
		{"duplicate block key", "a: 1\n'a': 2", 2},
		{"duplicate flow key", "{a: 1,\n 'a': 2}", 2},
		{"invalid flow separator", "[[], {} {}]", 1},
		{"empty flow item", "[x, , y]", 1},
		{"unterminated flow", "[a,\n", 2},
		{"document marker within flow", "[\n--- ,\n...\n]", 2},
		{"underindented flow content", "v: [one,\ntwo]", 2},
		{"underindented flow close", "outer:\n  v: [one,\n   two\n]", 4},
		{"missing flow colon", "{a, b}", 1},
		{"text after flow", "[a] extra", 1},
		{"unterminated flow string", "[a, 'open]", 1},
		{"text after quote", "'a' extra", 1},
		{"unseparated comment", "a: 'b'#comment", 1},
		{"unterminated block quote", "a: \"open", 1},
		{"bad escape", `a: "\j"`, 1},
		{"short escape", `a: "\u123"`, 1},
		{"non-scalar Unicode escape", `a: "\uD800"`, 1},
		{"invalid block header", "a: |0\n  b", 1},
		{"overindented leading empty line", "a: |\n    \n  content", 2},
		{"plain scalar continuation", "a: one\n  two", 2},
		{"reserved plain scalar", "a: @something", 1},
		{"mapping as block value", "a: name: b", 1},
		{"unexpected mapping indentation", "a: [one]\n b: two", 2},
		{"unexpected sequence indentation", "- [one]\n - two", 2},
		{"mixed map and sequence", "a: 1\n- x", 2},
		{"missing block colon", "a: 1\nbroken", 2},
		{"missing quoted key colon", "a: 1\n'key'", 2},
		{"empty block key", ": value", 1},
		{"explicit complex key", "? key\n: value", 1},
		{"block alias", "a: *old", 1},
		{"block anchor key", "&key a: x", 1},
		{"merge key", "<<: {}", 1},
		{"flow alias", "a: [*old]", 1},
		{"flow tag key", "{!tag a: v}", 1},
		{"flow merge key", "{<<: {a: b}}", 1},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var dst any
			err := Unmarshal([]byte(tt.doc), &dst)
			if err == nil || !strings.Contains(err.Error(), fmt.Sprintf("line %d:", tt.line)) {
				t.Errorf("Unmarshal(%q) = %v, want an error on line %d", tt.doc, err, tt.line)
			}
		})
	}
	var dst any
	if err := Unmarshal([]byte{0xff}, &dst); err == nil || !strings.Contains(err.Error(), "UTF-8") {
		t.Errorf("invalid UTF-8: %v", err)
	}
}

func TestUnmarshalKeyLength(t *testing.T) {
	key := strings.Repeat("界", 1022)
	for _, form := range []string{"%s: value", "{%s: value}"} {
		for _, raw := range []string{key + "ab", `"` + key + `"`} {
			var got map[string]string
			if err := Unmarshal([]byte(fmt.Sprintf(form, raw)), &got); err != nil {
				t.Errorf("1024-character key: %v", err)
			}
			err := Unmarshal([]byte(fmt.Sprintf(form, raw+" ")), &got)
			if err == nil || !strings.Contains(err.Error(), "line 1: mapping key exceeds 1024 characters") {
				t.Errorf("overlong key: %v", err)
			}
		}
	}
}

func TestUnmarshalNumericRange(t *testing.T) {
	inputs := []string{
		"18446744073709551616", "-9223372036854775809", "0x10000000000000000",
		"0o2000000000000000000000", "1e999", "-1.0e-999",
	}
	for _, s := range inputs {
		t.Run(s, func(t *testing.T) {
			doc := []byte("values:\n  - " + s)
			var got any
			err := Unmarshal(doc, &got)
			if err == nil || !strings.Contains(err.Error(), "line 2: values[0]:") || !strings.Contains(err.Error(), "out of range") {
				t.Errorf("error = %v, want a range error with line and path", err)
			}
			var text struct {
				Values []string `yaml:"values"`
			}
			if err := Unmarshal(doc, &text); err != nil || !reflect.DeepEqual(text.Values, []string{s}) {
				t.Errorf("text = %#v, %v", text, err)
			}
		})
	}
	var f float32
	if err := Unmarshal([]byte("1e-80"), &f); err == nil || !strings.Contains(err.Error(), "out of range") {
		t.Errorf("float32 underflow: %v", err)
	}
}

func TestDecodeErrors(t *testing.T) {
	var cfg struct {
		Ports   []int8        `yaml:"ports"`
		Enabled bool          `yaml:"enabled"`
		Timeout time.Duration `yaml:"timeout"`
		Ignored string        `yaml:"-"`
	}
	doc := "ports:\n  - 300\n  - '12'\nenabled: yes\ntimeout: later\nIgnored: value\nPorts: []"
	err := Unmarshal([]byte(doc), &cfg)
	if err == nil {
		t.Fatal("invalid configuration decoded successfully")
	}
	for _, want := range []string{
		"line 2: ports[0]:", "out of range", "line 3: ports[1]:", "line 4: enabled:",
		"line 5: timeout:", `line 6: unknown key "Ignored"`, `line 7: unknown key "Ports"`,
	} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("error %q does not include %q", err, want)
		}
	}
}

func FuzzUnmarshal(f *testing.F) {
	for _, doc := range []string{
		"", "field: [a, b]", "- name: a", "a: 1\nbroken", "{:}", "v: >\n  example\n",
		"x: " + strings.Repeat("[", 600), strings.Repeat("- ", 600) + "a",
	} {
		f.Add(doc)
	}
	f.Fuzz(func(t *testing.T, doc string) {
		var dst any
		_ = Unmarshal([]byte(doc), &dst)
	})
}

// Block and flow collections nest at most 512 levels, so a few kilobytes of
// brackets or dashes return an error instead of exhausting the stack.
func TestNestingLimit(t *testing.T) {
	indented := func(levels int) string {
		var b strings.Builder
		for i := range levels {
			b.WriteString(strings.Repeat(" ", i) + "k:\n")
		}
		return b.String()
	}
	flow := func(levels int) string { return strings.Repeat("[", levels) + strings.Repeat("]", levels) }
	dashes := func(levels int) string { return strings.Repeat("- ", levels) + "a" }
	// The root collection is level 0, so 512 collections hold their values
	// at level 512.
	for _, nested := range []func(int) string{flow, dashes, indented} {
		var v any
		if err := Unmarshal([]byte(nested(512)), &v); err != nil {
			t.Errorf("%.20s... at the limit: %v", nested(512), err)
		}
		if err := Unmarshal([]byte(nested(514)), &v); err == nil || !strings.Contains(err.Error(), "nesting exceeds 512 levels") {
			t.Errorf("%.20s...: %v", nested(514), err)
		}
	}
	for _, doc := range []string{
		"x: " + strings.Repeat("[", 4<<20),
		"x: " + strings.Repeat("{a: ", 600),
		strings.Repeat("- ", 2<<20) + "a",
		"- " + strings.Repeat("[", 600),
	} {
		var v any
		if err := Unmarshal([]byte(doc), &v); err == nil || !strings.Contains(err.Error(), "nesting exceeds 512 levels") {
			t.Errorf("%.20s...: %v", doc, err)
		}
	}
}

// TestLongFlowLine guards against rescanning a single-line flow collection
// to its end for every scalar in it, which took seconds for 1.8 MB. It
// compares the fastest of three decodes of two sizes, so the check holds
// under the race detector too: four times the input must not take sixteen
// times as long.
func TestLongFlowLine(t *testing.T) {
	decode := func(size int) time.Duration {
		var b strings.Builder
		b.WriteString("[")
		items := 1
		for ; b.Len() < size; items++ {
			b.WriteString("{a: 1},")
		}
		b.WriteString("{a: 1}]\n")
		doc := []byte(b.String())
		fastest := time.Duration(math.MaxInt64)
		for range 3 {
			var v []map[string]int
			start := time.Now()
			if err := Unmarshal(doc, &v); err != nil {
				t.Fatal(err)
			}
			fastest = min(fastest, time.Since(start))
			if len(v) != items || v[items-1]["a"] != 1 {
				t.Fatalf("got %d items, want %d", len(v), items)
			}
		}
		return fastest
	}
	small, large := decode(200_000), decode(800_000)
	if large > 8*small {
		t.Errorf("decoding 4 times the input took %.1f times as long (%v, %v)", float64(large)/float64(small), small, large)
	}
}

// TestAllocationBudget checks that a short document cannot make the decoder
// allocate a wide element type for every item.
func TestAllocationBudget(t *testing.T) {
	doc := strings.Repeat("- {}\n", 3000) // 15 KB
	var wide []struct{ B [1 << 16]byte }
	err := Unmarshal([]byte(doc), &wide)
	if !errors.Is(err, limit.ErrExceeded) || !errors.Is(err, codec.ErrMalformed) {
		t.Fatalf("Unmarshal = %v, want the allocation limit", err)
	}
	if strings.Count(err.Error(), "limit exceeded") != 1 {
		t.Errorf("error repeated: %v", err)
	}
	var small []struct{ B [64]byte }
	if err := Unmarshal([]byte(doc), &small); err != nil || len(small) != 3000 {
		t.Fatalf("Unmarshal = %v, %d items", err, len(small))
	}
}
