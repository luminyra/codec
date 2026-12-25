package toml

import (
	"errors"
	"math"
	"net/netip"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/luminyra/codec"
	"github.com/luminyra/codec/internal/limit"
)

// decode returns the document as generic values.
func decode(t *testing.T, doc string) map[string]any {
	t.Helper()
	var m map[string]any
	if err := Unmarshal([]byte(doc), &m); err != nil {
		t.Fatalf("Unmarshal(%q): %v", doc, err)
	}
	return m
}

func TestValues(t *testing.T) {
	tests := []struct {
		doc  string
		want any
	}{
		// Strings.
		{`v = "a\tb\n\"q\" \\ \u00e9 \U0001F600"`, "a\tb\n\"q\" \\ é 😀"},
		{`v = 'C:\Users\x'`, `C:\Users\x`},
		{"v = \"\"\"\nline1\nline2\"\"\"", "line1\nline2"},
		{"v = \"\"\"\r\nwin\r\n\"\"\"", "win\n"},
		{"v = \"\"\"a \\\n    b \\\n\n  c\"\"\"", "a b c"},
		{`v = """two ""quotes"" here"""`, `two ""quotes"" here`},
		{`v = """ends with quote""""`, `ends with quote"`},
		{`v = """ends with two"""""`, `ends with two""`},
		{"v = '''\nraw \\n ''text'' '''", "raw \\n ''text'' "},
		{`v = ''''one quote''''`, `'one quote'`},
		{`v = ""`, ""},
		// Integers.
		{`v = +99`, int64(99)},
		{`v = -17`, int64(-17)},
		{`v = 0`, int64(0)},
		{`v = -0`, int64(0)},
		{`v = 1_000_000`, int64(1000000)},
		{`v = 0xDEAD_beef`, int64(0xdeadbeef)},
		{`v = 0o755`, int64(0o755)},
		{`v = 0b1101_0110`, int64(0b11010110)},
		{`v = 9223372036854775807`, int64(math.MaxInt64)},
		{`v = -9223372036854775808`, int64(math.MinInt64)},
		// Floats.
		{`v = +1.0`, 1.0},
		{`v = 3.1415`, 3.1415},
		{`v = -0.01`, -0.01},
		{`v = 5e+22`, 5e22},
		{`v = 1e06`, 1e6},
		{`v = -2E-2`, -2e-2},
		{`v = 6.626e-34`, 6.626e-34},
		{`v = 224_617.445_991`, 224617.445991},
		{`v = inf`, math.Inf(1)},
		{`v = +inf`, math.Inf(1)},
		{`v = -inf`, math.Inf(-1)},
		// Booleans.
		{`v = true`, true},
		{`v = false`, false},
		// Date-times: offset ones are time.Time, local ones their text.
		{`v = 1979-05-27T07:32:00Z`, time.Date(1979, 5, 27, 7, 32, 0, 0, time.UTC)},
		{`v = 1979-05-27T00:32:00.999999-07:00`, time.Date(1979, 5, 27, 0, 32, 0, 999999000, time.FixedZone("", -7*3600))},
		{`v = 1979-05-27 07:32:00z`, time.Date(1979, 5, 27, 7, 32, 0, 0, time.UTC)},
		{`v = 1979-05-27T07:32:00`, "1979-05-27T07:32:00"},
		{`v = 1979-05-27`, "1979-05-27"},
		{`v = 07:32:00.5`, "07:32:00.5"},
		// Arrays.
		{`v = []`, []any{}},
		{`v = [1, 2, 3]`, []any{int64(1), int64(2), int64(3)}},
		{"v = [\n  1,\n  # comment\n  'a', [true],\n]", []any{int64(1), "a", []any{true}}},
		{`v = [{a = 1}, {}]`, []any{map[string]any{"a": int64(1)}, map[string]any{}}},
		// Inline tables.
		{`v = {}`, map[string]any{}},
		{`v = { a = 1, b.c = "x", "d e" = [] }`, map[string]any{"a": int64(1), "b": map[string]any{"c": "x"}, "d e": []any{}}},
	}
	for _, tt := range tests {
		t.Run(tt.doc, func(t *testing.T) {
			got := decode(t, tt.doc)["v"]
			if want, ok := tt.want.(time.Time); ok {
				if g, ok := got.(time.Time); !ok || !g.Equal(want) {
					t.Errorf("got %v, want %v", got, want)
				}
				return
			}
			if !reflect.DeepEqual(got, tt.want) {
				t.Errorf("got %#v, want %#v", got, tt.want)
			}
		})
	}
	if v := decode(t, "v = nan")["v"].(float64); !math.IsNaN(v) {
		t.Errorf("nan = %v", v)
	}
}

func TestTables(t *testing.T) {
	doc := `
# A document from the TOML specification.
title = "TOML Example"
"quoted key" = 1
bare-key_1 = 2
site."google.com" = true
3.14159 = "pi"

[owner]
name = "Tom"

[servers.alpha]
ip = "10.0.0.1"

[servers.beta]  # comment after a header
ip = "10.0.0.2"

[ a . "b c" ]
d = 1

[fruit]
apple.color = "red"
apple.taste.sweet = true

[fruit.apple.texture]
smooth = true

[x.y.z]
[x]
w = 1

[[products]]
name = "Hammer"

[[products]]

[[products]]
name = "Nail"
[products.meta]
sku = 284758393

[[fruits]]
name = "apple"
[[fruits.varieties]]
name = "red delicious"
[[fruits.varieties]]
name = "granny smith"
`
	want := map[string]any{
		"title":      "TOML Example",
		"quoted key": int64(1),
		"bare-key_1": int64(2),
		"site":       map[string]any{"google.com": true},
		"3":          map[string]any{"14159": "pi"},
		"owner":      map[string]any{"name": "Tom"},
		"servers": map[string]any{
			"alpha": map[string]any{"ip": "10.0.0.1"},
			"beta":  map[string]any{"ip": "10.0.0.2"},
		},
		"a": map[string]any{"b c": map[string]any{"d": int64(1)}},
		"fruit": map[string]any{"apple": map[string]any{
			"color":   "red",
			"taste":   map[string]any{"sweet": true},
			"texture": map[string]any{"smooth": true},
		}},
		"x": map[string]any{"w": int64(1), "y": map[string]any{"z": map[string]any{}}},
		"products": []any{
			map[string]any{"name": "Hammer"},
			map[string]any{},
			map[string]any{"name": "Nail", "meta": map[string]any{"sku": int64(284758393)}},
		},
		"fruits": []any{map[string]any{
			"name": "apple",
			"varieties": []any{
				map[string]any{"name": "red delicious"},
				map[string]any{"name": "granny smith"},
			},
		}},
	}
	if got := decode(t, doc); !reflect.DeepEqual(got, want) {
		t.Errorf("got  %#v\nwant %#v", got, want)
	}
}

func TestDottedKeyDefinesImplicitParent(t *testing.T) {
	got := decode(t, "[a.b.c]\nx = 3\n[a]\nb.d = 1\nb.e = 2")
	want := map[string]any{"a": map[string]any{"b": map[string]any{
		"c": map[string]any{"x": int64(3)}, "d": int64(1), "e": int64(2),
	}}}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("got %#v, want %#v", got, want)
	}
}

func TestSyntaxErrors(t *testing.T) {
	tests := []struct {
		doc, want string
	}{
		// Keys and lines.
		{"= 1", "line 1: expected a key"},
		{"a 1", "line 1: expected = after the key"},
		{"a = 1 b = 2", "line 1: expected the end of the line"},
		{"a =", "line 1: expected a value"},
		{"a = 1\na = 2", `line 2: key "a" is defined twice`},
		{"a.b = 1\na = 2", `line 2: key "a" is defined twice`},
		{"a = 1\na.b = 2", `line 2: key "a" is already defined`},
		{"a = 1 # \x01", "control character in comment"},
		{"a = 1\r", "expected the end of the line"},
		{"a = \xff", "not valid UTF-8"},
		// Tables.
		{"[a]\n[a]", `line 2: table "a" is defined twice`},
		{"[a.b]\n[a.b]", `table "a.b" is defined twice`},
		{"a.b = 1\n[a]", `table "a" is defined twice`},
		{"[fruit]\napple.color = 'red'\n[fruit.apple]", `table "fruit.apple" is defined twice`},
		{"[a.b.c]\n[a]\nb.d = 1\n[a.b]", `table "a.b" is defined twice`},
		{"[a.b.c]\n[a]\nb.c.x = 1", `key "b.c" is already defined`},
		{"a = 1\n[a.b]", `key "a" is not a table that can be extended`},
		{"a = {b = 1}\n[a.c]", `key "a" is not a table that can be extended`},
		{"a = {b = 1}\na.c = 2", `key "a" is already defined`},
		{"a = {b.c = 1}\n[a.b.d]", `key "a" is not a table that can be extended`},
		{"a = [1]\n[[a]]", `key "a" is not an array of tables`},
		{"[[a]]\n[a]", `table "a" is defined twice`},
		{"[a]\n[[a]]", `key "a" is not an array of tables`},
		{"[a", "expected ] after the table name"},
		{"[[a]", "expected ]] after the table name"},
		{"[]", "expected a key"},
		// Strings.
		{`a = "open`, "unterminated string"},
		{"a = \"line\nbreak\"", "unterminated string"},
		{`a = 'open`, "unterminated string"},
		{`a = """open`, "unterminated string"},
		{`a = "\x"`, "invalid escape in string"},
		{`a = "\u12"`, "invalid Unicode escape"},
		{`a = "\uD800"`, "invalid Unicode escape"},
		{"a = \"\x01\"", "control character in string"},
		{"a = '\x01'", "control character in string"},
		{"a = \"\"\"\x7f\"\"\"", "control character in string"},
		{"a = \"\"\"x\r y\"\"\"", "control character in string"},
		{"a = \"\"\"x \\  \ry\"\"\"", "control character in string"},
		{`a = """x""""""`, "too many quotes in a row"},
		// Numbers.
		{"a = 01", "invalid value; put strings in quotes"},
		{"a = 1__0", "invalid value; put strings in quotes"},
		{"a = _1", "invalid value; put strings in quotes"},
		{"a = 1_", "invalid value; put strings in quotes"},
		{"a = 0x", "invalid value; put strings in quotes"},
		{"a = 0xG", "invalid value; put strings in quotes"},
		{"a = +0x1", "invalid value; put strings in quotes"},
		{"a = 9223372036854775808", "integer out of range"},
		{"a = 0x8000000000000000", "out of range"},
		{"a = 1.", "invalid value; put strings in quotes"},
		{"a = .1", "invalid value; put strings in quotes"},
		{"a = 1e", "invalid value; put strings in quotes"},
		{"a = 1e999", "float out of range"},
		{"a = -1e-999", "float out of range"},
		{"a = truee", "invalid value; put strings in quotes"},
		// Date-times.
		{"a = 1979-13-27", "invalid date-time"},
		{"a = 1979-05-27X07:32:00", `invalid date-time`},
		{"a = 1979-05-27T7:32:00", `invalid date-time`},
		{"a = 1979-05-27T07:32:00.", `invalid date-time`},
		{"a = 1979-05-27T07:32:00+0700", `invalid date-time`},
		{"a = 1979-05-27T", `invalid date-time`},
		{"a = 1979-05-27T00:32:00+00:60", `invalid date-time`},
		{"a = 1979-05-27T00:32:00-24:00", `invalid date-time`},
		{"a = 07:32:00Z", `invalid date-time`},
		{"a = 25:00:00", `invalid date-time`},
		// Arrays and inline tables.
		{"a = [1 2]", "expected , or ] in the array"},
		{"a = [1,", "expected a value"},
		{"a = {b = 1,}", "expected a key"},
		{"a = {b = 1\n}", "expected , or } in the inline table"},
		{"a = {b = 1, b = 2}", `key "b" is defined twice`},
	}
	for _, tt := range tests {
		t.Run(tt.doc, func(t *testing.T) {
			var m map[string]any
			err := Unmarshal([]byte(tt.doc), &m)
			if err == nil || !strings.Contains(err.Error(), tt.want) {
				t.Errorf("error = %v, want %q", err, tt.want)
			}
		})
	}
}

type server struct {
	Addr    string        `toml:"addr"`
	Timeout time.Duration `toml:"timeout"`
}

type common struct {
	Name string `toml:"name"`
}

type config struct {
	common
	Server  server            `toml:"server"`
	Workers int               `toml:"workers"`
	Rate    float32           `toml:"rate"`
	Debug   bool              `toml:"debug"`
	Labels  map[string]string `toml:"labels"`
	Peers   []netip.Addr      `toml:"peers"`
	Started time.Time         `toml:"started"`
	Day     time.Time         `toml:"day"`
	Port    *uint16           `toml:"port"`
	Extra   any               `toml:"extra"`
	Skipped string            `toml:"-"`
	Kept    string            `toml:"kept"`
}

func TestStruct(t *testing.T) {
	doc := `
name = "orders"
workers = 8
rate = 2
debug = true
peers = ["10.0.0.1", "::1"]
started = 2024-01-02T03:04:05Z
day = 2024-01-02
port = 8080
extra = { a = [1, "x"] }

[server]
addr = ":8443"
timeout = "1m30s"

[labels]
team = "core"
`
	cfg := config{Kept: "earlier", Labels: map[string]string{"tier": "1"}}
	if err := Unmarshal([]byte(doc), &cfg); err != nil {
		t.Fatal(err)
	}
	port := uint16(8080)
	want := config{
		Name:    "orders",
		Server:  server{Addr: ":8443", Timeout: 90 * time.Second},
		Workers: 8,
		Rate:    2,
		Debug:   true,
		Labels:  map[string]string{"tier": "1", "team": "core"},
		Peers:   []netip.Addr{netip.MustParseAddr("10.0.0.1"), netip.MustParseAddr("::1")},
		Started: time.Date(2024, 1, 2, 3, 4, 5, 0, time.UTC),
		Day:     time.Date(2024, 1, 2, 0, 0, 0, 0, time.Local),
		Port:    &port,
		Extra:   map[string]any{"a": []any{int64(1), "x"}},
		Kept:    "earlier",
	}
	if !reflect.DeepEqual(cfg, want) {
		t.Errorf("got  %+v\nwant %+v", cfg, want)
	}
}

func TestShallowerEmbeddedFieldWins(t *testing.T) {
	type nested struct {
		Value int `toml:"value"`
	}
	type deep struct{ nested }
	type shallow struct {
		Number int `toml:"value"`
	}
	var cfg struct {
		deep
		shallow
	}
	if err := Unmarshal([]byte("value = 42"), &cfg); err != nil {
		t.Fatal(err)
	}
	if cfg.Number != 42 || cfg.Value != 0 {
		t.Fatalf("shallow = %d, deep = %d", cfg.Number, cfg.Value)
	}
}

func TestDecodeErrors(t *testing.T) {
	doc := `
nmae = "typo"
workers = "8"
rate = 1e40
debug = 1
port = -1
peers = "10.0.0.1"
labels = 3
day = "2024-01-02"
Skipped = "x"

[server]
timeout = 30
addr = [1]
`
	var cfg config
	err := Unmarshal([]byte(doc), &cfg)
	want := []string{
		`toml: line 2: unknown key "nmae"`,
		`line 3: workers: cannot use a quoted string as int`,
		`line 4: rate: float out of range for float32`,
		`line 5: debug: cannot use an integer as bool`,
		`line 6: port: integer out of range for uint16`,
		`line 7: peers: want a list for []netip.Addr`,
		`line 8: labels: want a table for map[string]string`,
		`line 9: day: invalid time.Time; want a time such as`,
		`line 10: unknown key "Skipped"`,
		`line 13: server.timeout: cannot use an integer as time.Duration; write durations as strings such as "30s"`,
		`line 14: server.addr: want a single value for string`,
	}
	if err == nil {
		t.Fatal("no error")
	}
	got := strings.Split(err.Error(), "\n")
	for i := range max(len(got), len(want)) {
		g, w := "", ""
		if i < len(got) {
			g = got[i]
		}
		if i < len(want) {
			w = want[i]
		}
		if !strings.HasPrefix(g, w) || w == "" {
			t.Errorf("error %d = %q, want %q", i, g, w)
		}
	}
}

func TestUnmarshalTarget(t *testing.T) {
	var cfg config
	for _, v := range []any{nil, cfg, (*config)(nil)} {
		if err := Unmarshal([]byte("a = 1"), v); err == nil || !strings.Contains(err.Error(), "non-nil pointer") {
			t.Errorf("Unmarshal into %T: error = %v", v, err)
		}
	}
}

// Arrays and inline tables nest at most 512 levels below the root table, so
// unclosed brackets return an error instead of exhausting the stack.
func TestNestingLimit(t *testing.T) {
	nested := func(open, close string, levels int) string {
		return "x = " + strings.Repeat(open, levels) + strings.Repeat(close, levels)
	}
	var v any
	if err := Unmarshal([]byte(nested("[", "]", 512)), &v); err != nil {
		t.Fatalf("512 arrays: %v", err)
	}
	for _, doc := range []string{
		nested("[", "]", 513),
		"x = " + strings.Repeat("[", 4<<20),
		nested("{a=", "}", 513),
		"x = " + strings.Repeat("[{a=", 300),
	} {
		if err := Unmarshal([]byte(doc), &v); err == nil || !strings.Contains(err.Error(), "line 1: nesting exceeds 512 levels") {
			t.Errorf("%.20s...: %v", doc, err)
		}
	}
	// Dotted keys nest tables too, one per part.
	key := strings.Repeat("a.", 511) + "a"
	if err := Unmarshal([]byte(key+" = 1"), &v); err != nil {
		t.Fatalf("512 key parts: %v", err)
	}
	for _, doc := range []string{"a." + key + " = 1", "[" + key + ".a]", "x = {" + key + ".a = 1}"} {
		if err := Unmarshal([]byte(doc), &v); err == nil || !strings.Contains(err.Error(), "more than 512 parts") {
			t.Errorf("%.20s...: %v", doc, err)
		}
	}
	// A table nested by inline tables and dotted keys together is limited
	// when decoding.
	if err := Unmarshal([]byte("x = "+strings.Repeat("{"+key+" = ", 2)+"1}}"), &v); err == nil || !strings.Contains(err.Error(), "nesting exceeds 512 levels") {
		t.Errorf("deep dotted inline tables: %v", err)
	}
}

// TestAllocationBudget checks that a short document cannot make the decoder
// allocate a wide element type for every item.
func TestAllocationBudget(t *testing.T) {
	doc := "x = [" + strings.Repeat("{},", 3000) + "]\n"
	var wide struct {
		X []struct{ B [1 << 16]byte } `toml:"x"`
	}
	if err := Unmarshal([]byte(doc), &wide); !errors.Is(err, limit.ErrExceeded) || !errors.Is(err, codec.ErrMalformed) {
		t.Fatalf("Unmarshal = %v, want the allocation limit", err)
	}
	var small struct {
		X []struct{ B [64]byte } `toml:"x"`
	}
	if err := Unmarshal([]byte(doc), &small); err != nil || len(small.X) != 3000 {
		t.Fatalf("Unmarshal = %v, %d items", err, len(small.X))
	}
}
