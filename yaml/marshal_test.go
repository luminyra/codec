package yaml

import (
	"math"
	"net/netip"
	"reflect"
	"strings"
	"testing"
	"time"
)

func TestMarshalConfig(t *testing.T) {
	type Network struct {
		Ports []uint16 `yaml:"ports"`
	}
	type config struct {
		Network
		Addr    netip.Addr        `yaml:"addr"`
		Timeout time.Duration     `yaml:"timeout"`
		Bytes   []byte            `yaml:"bytes"`
		Names   map[string]string `yaml:"names"`
		Ignored chan int          `yaml:"-"`
	}
	want := config{
		Ports: []uint16{80, 443},
		Addr:  netip.MustParseAddr("2001:db8::1"), Timeout: 2 * time.Second,
		Bytes: []byte("text\x00\n"), Names: map[string]string{"<<": "no", "true": "012"},
	}
	data, err := Marshal(&want)
	if err != nil {
		t.Fatal(err)
	}
	output := "\"addr\": \"2001:db8::1\"\n\"bytes\": \"text\\x00\\n\"\n" +
		"\"names\":\n  \"<<\": \"no\"\n  \"true\": \"012\"\n" +
		"\"ports\":\n  - 80\n  - 443\n\"timeout\": \"2s\"\n"
	if string(data) != output {
		t.Errorf("got:\n%s\nwant:\n%s", data, output)
	}
	var got config
	if err := Unmarshal(data, &got); err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("got %+v, want %+v", got, want)
	}
}

func TestMarshalCollections(t *testing.T) {
	want := []any{
		map[string]any{"empty": map[string]any{}, "items": []any{true, false, nil, []any{}}},
		[]any{[]any{"a", int64(-9)}, uint64(math.MaxUint64)},
	}
	data, err := Marshal(want)
	if err != nil {
		t.Fatal(err)
	}
	var got any
	if err := Unmarshal(data, &got); err != nil {
		t.Fatalf("%s\n%v", data, err)
	}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("got %#v, want %#v", got, want)
	}
	for _, input := range []any{nil, (*string)(nil), []int(nil), map[string]int(nil)} {
		data, err := Marshal(input)
		if err != nil || string(data) != "null\n" {
			t.Errorf("Marshal(%#v) = %q, %v", input, data, err)
		}
	}
}

func TestMarshalStrings(t *testing.T) {
	stringsToEncode := []string{
		"", "~", "null", "true", "123", ".inf", "---", "...", "a: b", "*alias",
		"\"quotes\" and \\slashes", " \t# a comment\nnext line",
		"\x00\x01\x07\b\t\n\v\f\r\x1b\x7f\u0085\u009f\u2028\u2029\ufeff",
		"é 🍵",
	}
	want := make(map[string]string, len(stringsToEncode))
	for _, s := range stringsToEncode {
		want[s] = s
	}
	data, err := Marshal(want)
	if err != nil {
		t.Fatal(err)
	}
	var got map[string]any
	if err := Unmarshal(data, &got); err != nil {
		t.Fatalf("%s\n%v", data, err)
	}
	for key, value := range want {
		if got[key] != value {
			t.Errorf("key %q = %#v, want %q", key, got[key], value)
		}
	}
}

func TestMarshalFloats(t *testing.T) {
	tests := []struct {
		v    float64
		want string
	}{
		{1, "1.0"}, {1.25, "1.25"}, {1e20, "1.0e+20"}, {1.25e-20, "1.25e-20"},
		{math.Copysign(0, -1), "-0.0"}, {math.Inf(1), ".inf"}, {math.Inf(-1), "-.inf"}, {math.NaN(), ".nan"},
	}
	for _, tt := range tests {
		t.Run(tt.want, func(t *testing.T) {
			data, err := Marshal(tt.v)
			if err != nil || string(data) != tt.want+"\n" {
				t.Fatalf("Marshal = %q, %v, want %q", data, err, tt.want+"\n")
			}
			var typed float64
			var generic any
			for _, dst := range []any{&typed, &generic} {
				if err := Unmarshal(data, dst); err != nil {
					t.Fatal(err)
				}
			}
			fromAny, ok := generic.(float64)
			if !ok {
				t.Fatalf("decoded as %T, want float64", generic)
			}
			for _, got := range []float64{typed, fromAny} {
				if math.Float64bits(got) != math.Float64bits(tt.v) && !(math.IsNaN(got) && math.IsNaN(tt.v)) {
					t.Errorf("got %v, want %v", got, tt.v)
				}
			}
		})
	}
}

func TestMarshalFloat32(t *testing.T) {
	want := []float32{0.1, math.SmallestNonzeroFloat32, math.MaxFloat32}
	data, err := Marshal(want)
	if err != nil {
		t.Fatal(err)
	}
	var got []float32
	if err := Unmarshal(data, &got); err != nil || !reflect.DeepEqual(got, want) {
		t.Errorf("float32 round trip = %v, %v, want %v", got, err, want)
	}
}

func TestMarshalErrors(t *testing.T) {
	cycle := map[string]any{}
	cycle["self"] = cycle
	for _, input := range []any{
		cycle, make(chan int), map[int]string{1: "x"}, "invalid \xff",
		map[string]any{"outer": []any{map[string]int{strings.Repeat("界", 1025): 1}}},
	} {
		data, err := Marshal(input)
		if err == nil || data != nil {
			t.Errorf("Marshal(%T) = %q, %v, want no output and an error", input, data, err)
		}
	}
}

func TestMarshalLongKeys(t *testing.T) {
	for _, tt := range []struct {
		name, key, spelling string
	}{
		{"double", strings.Repeat("界", 1022), `"` + strings.Repeat("界", 1022) + `"`},
		{"plain 1023", strings.Repeat("界", 1023), strings.Repeat("界", 1023)},
		{"plain 1024", strings.Repeat("a", 1023) + ":", strings.Repeat("a", 1023) + ":"},
		{"single", strings.Repeat(`\`, 1022), "'" + strings.Repeat(`\`, 1022) + "'"},
		{"doubled apostrophe", strings.Repeat(`\`, 1020) + "'", "'" + strings.Repeat(`\`, 1020) + "'''"},
		{"short escapes", strings.Repeat("\x00", 511), `"` + strings.Repeat(`\0`, 511) + `"`},
		{"compact tab", "@\t" + strings.Repeat("a", 1020), "'@\t" + strings.Repeat("a", 1020) + "'"},
		{"C1 control escapes", strings.Repeat("\u0080", 255), `"` + strings.Repeat(`\x80`, 255) + `"`},
		{"mixed controls", strings.Repeat("\x1b", 500) + "\uffff", `"` + strings.Repeat(`\e`, 500) + `\uffff"`},
		{"Unicode separator", strings.Repeat("\u2028", 500), "'" + strings.Repeat("\u2028", 500) + "'"},
		{"literal Unicode separator", strings.Repeat("\u2028", 1022), "'" + strings.Repeat("\u2028", 1022) + "'"},
		{"literal separator with controls", strings.Repeat("\u2028", 1020) + "\a", `"` + strings.Repeat("\u2028", 1020) + `\a"`},
	} {
		t.Run(tt.name, func(t *testing.T) {
			want := map[string]bool{tt.key: true}
			data, err := Marshal(want)
			if err != nil {
				t.Fatal(err)
			}
			if string(data) != tt.spelling+": true\n" {
				t.Errorf("unexpected mapping key spelling: %q", data)
			}
			var got map[string]bool
			if err := Unmarshal(data, &got); err != nil || !reflect.DeepEqual(got, want) {
				t.Errorf("round trip failed: %v, %v", got, err)
			}
		})
	}
	for _, key := range []string{
		strings.Repeat("x", 1025), strings.Repeat("1", 1024), "#" + strings.Repeat("x", 1023),
		strings.Repeat("x", 1021) + ": x", strings.Repeat("\x00", 512),
	} {
		if out, err := Marshal(map[string]bool{key: true}); err == nil || out != nil {
			t.Errorf("unrepresentable key: output %q, error %v", out, err)
		}
	}
}
