package toml_test

import (
	"math"
	"net/netip"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/luminyra/codec/toml"
)

func TestMarshalRoundTrip(t *testing.T) {
	type Endpoint struct {
		Host netip.Addr `toml:"address"`
		Port uint16     `toml:"port"`
	}
	type Config struct {
		Endpoint
		Data    []byte            `toml:"data"`
		Clock   time.Time         `toml:"clock"`
		Timeout time.Duration     `toml:"timeout"`
		Labels  map[string]string `toml:"more.labels"`
		Peers   []Endpoint        `toml:"peers"`
		Empty   []string          `toml:"empty"`
		Unused  *bool             `toml:"unused,omitempty"`
		Ignore  bool              `toml:"-"`
	}
	v := Config{
		Endpoint: Endpoint{netip.MustParseAddr("192.0.2.1"), 8080},
		Data:     []byte("text with\ncontrols\x00\x01\b\t\r\x7f, \"quotes\", \\ and 🐟"),
		Clock:    time.Date(1979, 5, 27, 7, 32, 0, 123456789, time.UTC),
		Timeout:  3*time.Minute + time.Microsecond,
		Labels:   map[string]string{"": "", "引号\"\\\n": "值"},
		Peers:    []Endpoint{{netip.MustParseAddr("2001:db8::1"), 65535}},
		Empty:    []string{},
		Ignore:   true,
	}
	data, err := toml.Marshal(&v)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(data), "unused") || strings.Contains(string(data), "Ignore") {
		t.Fatalf("document contains excluded fields: %s", data)
	}
	var got Config
	if err := toml.Unmarshal(data, &got); err != nil {
		t.Fatal(err)
	}
	v.Ignore = false
	if !reflect.DeepEqual(got, v) {
		t.Errorf("round trip = %#v, want %#v", got, v)
	}
}

func TestMarshalDocument(t *testing.T) {
	v := map[string]any{
		"z":       []any{map[string]int{}, true},
		"empty":   []int{},
		"table":   map[string]string{"b": "second", "a": "first"},
		"123":     uint64(math.MaxInt64),
		"array":   [2]int{1, 2},
		"dot.key": false,
		"floor":   int64(math.MinInt64),
		"":        "",
	}
	want := `"" = ""
123 = 9223372036854775807
array = [1, 2]
"dot.key" = false
empty = []
floor = -9223372036854775808
table = {a = "first", b = "second"}
z = [{}, true]
`
	for range 3 {
		got, err := toml.Marshal(v)
		if err != nil || string(got) != want {
			t.Fatalf("Marshal = %s, %v; want %s", got, err, want)
		}
	}
	var got map[string]any
	if err := toml.Unmarshal([]byte(want), &got); err != nil {
		t.Fatal(err)
	}
	if got["123"] != int64(math.MaxInt64) || got["floor"] != int64(math.MinInt64) {
		t.Errorf("integer limits changed: %v", got)
	}
	for _, v := range []any{struct{}{}, map[string]int{}} {
		data, err := toml.Marshal(v)
		if err != nil || len(data) != 0 {
			t.Errorf("empty table: %q, %v", data, err)
		}
	}
}

func TestMarshalFloats(t *testing.T) {
	values := []float64{
		0, math.Copysign(0, -1), 1, -2, 1e60, math.SmallestNonzeroFloat64,
		math.MaxFloat64, math.Inf(-1), math.Inf(1), math.NaN(), math.Copysign(math.NaN(), -1),
	}
	data, err := toml.Marshal(map[string][]float64{"values": values})
	if err != nil {
		t.Fatal(err)
	}
	var out map[string][]any
	if err := toml.Unmarshal(data, &out); err != nil {
		t.Fatal(err)
	}
	for i, want := range values {
		got, ok := out["values"][i].(float64)
		if !ok || math.Float64bits(got) != math.Float64bits(want) {
			t.Errorf("float %d = %T %v, want %v with the same sign", i, out["values"][i], got, want)
		}
	}
}

func TestMarshalTime(t *testing.T) {
	for _, offset := range []int{0, -7 * 3600, 5*3600 + 45*60, 23*3600 + 59*60} {
		tm := time.Date(2024, 2, 29, 23, 4, 3, 123456789, time.FixedZone("test", offset))
		data, err := toml.Marshal(map[string]time.Time{"t": tm})
		if err != nil {
			t.Fatal(err)
		}
		var out map[string]any
		if err := toml.Unmarshal(data, &out); err != nil {
			t.Fatal(err)
		}
		got, ok := out["t"].(time.Time)
		_, gotOffset := got.Zone()
		if !ok || !got.Equal(tm) || gotOffset != offset {
			t.Errorf("offset %d: got %#v, want %v", offset, out["t"], tm)
		}
	}
}

func TestTemporalRepresentations(t *testing.T) {
	previous := time.Local
	t.Cleanup(func() { time.Local = previous })
	time.Local = time.FixedZone("test", 90*60)
	for _, tt := range []struct {
		name, input, generic, typed string
	}{
		{"date", "2024-02-29", `"2024-02-29"`, "2024-02-29T00:00:00+01:30"},
		{"time", "16:45:30.1234567899", `"16:45:30.1234567899"`, "0000-01-01T16:45:30.123456789+01:30"},
		{"local datetime", "2024-02-29 16:45:30", `"2024-02-29 16:45:30"`, "2024-02-29T16:45:30+01:30"},
		{"offset datetime", "2024-02-29t16:45:30.1234567899z", "2024-02-29T16:45:30.123456789Z", "2024-02-29T16:45:30.123456789Z"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			input := []byte("value = " + tt.input)
			var generic any
			var typed map[string]time.Time
			for _, target := range []struct {
				v    any
				want string
			}{
				{&generic, tt.generic},
				{&typed, tt.typed},
			} {
				if err := toml.Unmarshal(input, target.v); err != nil {
					t.Fatal(err)
				}
				got, err := toml.Marshal(target.v)
				if err != nil || string(got) != "value = "+target.want+"\n" {
					t.Errorf("round trip through %T = %q, %v; want %s", target.v, got, err, target.want)
				}
			}
		})
	}
}

func TestNonexistentLocalTimes(t *testing.T) {
	for _, tt := range []struct{ zone, gap, adjacent string }{
		{"America/New_York", "2024-03-10T02:30:00", "2024-03-10T03:30:00"},
		{"Pacific/Apia", "2011-12-30", "2011-12-31"},
	} {
		t.Run(tt.zone, func(t *testing.T) {
			zone, err := time.LoadLocation(tt.zone)
			if err != nil {
				t.Fatal(err)
			}
			previous := time.Local
			t.Cleanup(func() { time.Local = previous })
			time.Local = zone
			doc := []byte("value = " + tt.gap)
			var generic map[string]any
			if err := toml.Unmarshal(doc, &generic); err != nil || generic["value"] != tt.gap {
				t.Fatalf("local literal = %#v, %v", generic, err)
			}
			var cfg struct {
				Value time.Time `toml:"value"`
			}
			if err := toml.Unmarshal([]byte("value = "+tt.adjacent), &cfg); err != nil {
				t.Fatal(err)
			}
			before := cfg.Value
			err = toml.Unmarshal(doc, &cfg)
			if err == nil || !strings.Contains(err.Error(), "does not exist in") || strings.Contains(err.Error(), tt.gap[:len("2006-01-02")]) || !cfg.Value.Equal(before) {
				t.Errorf("time in gap = %v, %v; want previous value %v and an error without the time", cfg.Value, err, before)
			}
		})
	}
}

// TOML has no null: nil members are left out and read back as nil.
func TestMarshalOmitsNil(t *testing.T) {
	type inner struct {
		A string `toml:"a"`
	}
	type config struct {
		P *inner         `toml:"p"`
		S []string       `toml:"s"`
		M map[string]int `toml:"m"`
		N string         `toml:"n"`
		L []inner        `toml:"l"`
		X map[string]any `toml:"x"`
	}
	in := config{N: "kept", L: []inner{{A: "a"}}, X: map[string]any{"gone": nil, "here": 1}}
	data, err := toml.Marshal(in)
	if err != nil {
		t.Fatal(err)
	}
	want := "l = [{a = \"a\"}]\nn = \"kept\"\nx = {here = 1}\n"
	if string(data) != want {
		t.Fatalf("Marshal = %q, want %q", data, want)
	}
	var out config
	if err := toml.Unmarshal(data, &out); err != nil {
		t.Fatal(err)
	}
	if out.P != nil || out.S != nil || out.M != nil || out.N != "kept" || len(out.L) != 1 {
		t.Errorf("round trip = %+v", out)
	}
	if data, err := toml.Marshal(map[string]any{"x": nil}); err != nil || string(data) != "" {
		t.Errorf("Marshal of only nil = %q, %v; want an empty document", data, err)
	}
}

func TestMarshalErrors(t *testing.T) {
	tests := []struct {
		name string
		v    any
		want string
	}{
		{"nil root", nil, "root"},
		{"scalar root", "text", "root"},
		{"array root", []int{1}, "root"},
		{"nil array item", map[string]any{"x": [1]*bool{}}, "[0]"},
		{"nested overflow", map[string]any{"x": map[string]any{"y": uint64(math.MaxInt64) + 1}}, "y"},
		{"year", map[string]any{"x": time.Date(10000, 1, 1, 0, 0, 0, 0, time.UTC)}, "year"},
		{"offset hours", map[string]any{"x": time.Unix(0, 0).In(time.FixedZone("invalid", 24*3600))}, "hour"},
		{"offset seconds", map[string]any{"x": time.Unix(0, 0).In(time.FixedZone("seconds", 19))}, "minutes"},
		{"bad key", map[string]int{"\xff": 1}, "UTF-8"},
		{"bad string", map[string]string{"x": "\xff"}, "UTF-8"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			data, err := toml.Marshal(tt.v)
			if err == nil || !strings.Contains(err.Error(), tt.want) || data != nil {
				t.Errorf("Marshal = %q, %v; want nil and an error containing %q", data, err, tt.want)
			}
		})
	}
}
