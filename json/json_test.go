package json

import (
	"encoding/json/jsontext"
	"encoding/json/v2"
	"errors"
	"log/slog"
	"math"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/luminyra/codec"
)

func TestMarshalRoundTrip(t *testing.T) {
	type config struct {
		Deadline *time.Duration           `json:"deadline"`
		Backoff  []time.Duration          `json:"backoff"`
		Limits   map[string]time.Duration `json:"limits"`
		Level    slog.Level               `json:"level"`
		Omit     time.Duration            `json:"omit,omitzero"`
		Private  string                   `json:"-"`
	}
	deadline := 90 * time.Second
	cfg := config{
		Deadline: &deadline,
		Backoff:  []time.Duration{0, -time.Millisecond},
		Limits:   map[string]time.Duration{"read": time.Second},
		Level:    slog.LevelWarn,
		Private:  "local",
	}
	data, err := Marshal(cfg)
	if err != nil {
		t.Fatal(err)
	}
	const want = `{"deadline":"1m30s","backoff":["0s","-1ms"],"limits":{"read":"1s"},"level":"WARN"}`
	if string(data) != want {
		t.Fatalf("Marshal = %s, want %s", data, want)
	}
	var decoded config
	if err := Unmarshal(data, &decoded); err != nil {
		t.Fatal(err)
	}
	cfg.Private = ""
	if !reflect.DeepEqual(decoded, cfg) {
		t.Errorf("Unmarshal = %+v, want %+v", decoded, cfg)
	}
}

func TestMarshalNil(t *testing.T) {
	for _, tt := range []struct {
		name string
		in   any
		want string
	}{
		{"interface", nil, "null"},
		{"pointer", (*time.Duration)(nil), "null"},
		{"slice", []time.Duration(nil), "[]"},
		{"map", map[string]time.Duration(nil), "{}"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			data, err := Marshal(tt.in)
			if err != nil || string(data) != tt.want {
				t.Errorf("Marshal = %s, %v; want %s", data, err, tt.want)
			}
		})
	}
}

func TestMarshalError(t *testing.T) {
	_, err := Marshal(struct {
		Limit float64 `json:"limit"`
	}{math.NaN()})
	e, ok := errors.AsType[*json.SemanticError](err)
	if !ok || e.JSONPointer != "/limit" {
		t.Errorf("Marshal = %v, want a semantic error at /limit", err)
	}
}

func TestUnmarshal(t *testing.T) {
	type db struct {
		Timeout time.Duration `json:"timeout"`
	}
	type config struct {
		Name     string                   `json:"name"`
		Timeout  time.Duration            `json:"timeout"`
		Optional *time.Duration           `json:"optional"`
		Backoff  []time.Duration          `json:"backoff"`
		Limits   map[string]time.Duration `json:"limits"`
		Level    slog.Level               `json:"level"`
		DB       db                       `json:"db"`
		Kept     string                   `json:"kept"`
	}
	cfg := config{Kept: "earlier source"}
	err := Unmarshal([]byte(`{
		"name": "svc",
		"timeout": "1m30s",
		"optional": "2s",
		"backoff": ["100ms", "1s"],
		"limits": {"read": "5s"},
		"level": "warn",
		"db": {"timeout": "250ms"}
	}`), &cfg)
	if err != nil {
		t.Fatal(err)
	}
	optional := 2 * time.Second
	want := config{
		Name:     "svc",
		Timeout:  90 * time.Second,
		Optional: &optional,
		Backoff:  []time.Duration{100 * time.Millisecond, time.Second},
		Limits:   map[string]time.Duration{"read": 5 * time.Second},
		Level:    slog.LevelWarn,
		DB:       db{Timeout: 250 * time.Millisecond},
		Kept:     "earlier source",
	}
	if !reflect.DeepEqual(cfg, want) {
		t.Errorf("got  %+v\nwant %+v", cfg, want)
	}
}

func TestUnmarshalErrors(t *testing.T) {
	type config struct {
		Name    string        `json:"name"`
		Timeout time.Duration `json:"timeout"`
	}
	tests := []struct {
		name, data, want string
	}{
		{"unknown member", `{"nmae": "svc"}`, `unknown object member name "nmae"`},
		{"case differs", `{"Name": "svc"}`, `unknown object member name "Name"`},
		{"bad duration", `{"timeout": "5x"}`, `"/timeout": time: unknown unit "x" in duration "5x"`},
		{"number duration", `{"timeout": 5}`, `"/timeout"`},
		{"syntax", `{"name": }`, "invalid character"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var cfg config
			err := Unmarshal([]byte(tt.data), &cfg)
			if err == nil || !strings.Contains(err.Error(), tt.want) {
				t.Errorf("error = %v, want it to contain %q", err, tt.want)
			}
			if !errors.Is(err, codec.ErrMalformed) || errors.Is(err, codec.ErrUnsupportedType) {
				t.Errorf("error %v is not only malformed", err)
			}
		})
	}
}

// Go types that JSON cannot hold, and targets that are not non-nil pointers,
// report codec.ErrUnsupportedType from both codecs.
func TestUnsupportedTypes(t *testing.T) {
	var n int
	for _, unmarshal := range []func([]byte, any) error{Unmarshal, Lenient.Unmarshal} {
		for _, target := range []any{nil, n, (*int)(nil), new(chan int), &struct{ F func() }{}} {
			if err := unmarshal([]byte(`{"F":1}`), target); !errors.Is(err, codec.ErrUnsupportedType) || errors.Is(err, codec.ErrMalformed) {
				t.Errorf("Unmarshal into %T = %v", target, err)
			}
		}
	}
	for _, v := range []any{make(chan int), struct{ F func() }{}, complex(1, 2)} {
		if _, err := Marshal(v); !errors.Is(err, codec.ErrUnsupportedType) {
			t.Errorf("Marshal(%T) = %v", v, err)
		}
	}
	if _, err := Marshal(math.NaN()); err == nil || errors.Is(err, codec.ErrUnsupportedType) {
		t.Errorf("Marshal(NaN) = %v", err)
	}
}

// JSON null sets a duration to zero, as it does for other values.
func TestNullDuration(t *testing.T) {
	cfg := struct{ T, U time.Duration }{time.Minute, time.Second}
	if err := Lenient.Unmarshal([]byte(`{"T":null}`), &cfg); err != nil || cfg.T != 0 || cfg.U != time.Second {
		t.Fatalf("cfg = %+v, %v", cfg, err)
	}
}

func TestInvalidDurationKeepsPreviousValue(t *testing.T) {
	cfg := struct {
		Timeout time.Duration `json:"timeout"`
	}{Timeout: time.Minute}
	err := Unmarshal([]byte(`{"timeout":"not a duration"}`), &cfg)
	if err == nil || cfg.Timeout != time.Minute {
		t.Fatalf("timeout = %v, err = %v", cfg.Timeout, err)
	}
}

func TestTimeOffsets(t *testing.T) {
	for _, offset := range []int{30, -3723} {
		when := time.Date(2026, 1, 2, 3, 4, 5, 678901234, time.FixedZone("", offset))
		_, err := Marshal(map[string][]time.Time{"times": {when}})
		e, ok := errors.AsType[*json.SemanticError](err)
		if !ok || e.JSONPointer != "/times/0" || !strings.Contains(err.Error(), "whole number of minutes") {
			t.Fatalf("offset %d: err = %v", offset, err)
		}
	}

	when := time.Date(2026, 1, 2, 3, 4, 5, 678901234, time.FixedZone("", 19800))
	cfg := struct {
		When time.Time `json:"when"`
		Zero time.Time `json:"zero,omitzero"`
	}{When: when}
	data, err := Marshal(cfg)
	if err != nil || string(data) != `{"when":"2026-01-02T03:04:05.678901234+05:30"}` {
		t.Fatalf("Marshal = %s, %v", data, err)
	}
	cfg.When = time.Time{}
	if err := Unmarshal(data, &cfg); err != nil || !cfg.When.Equal(when) {
		t.Fatalf("Unmarshal = %v, %v", cfg.When, err)
	}

	// Support for the format option depends on the standard library.
	tagged := struct {
		When time.Time `json:"when,format:unix"`
	}{When: when}
	want, stdErr := json.Marshal(tagged)
	got, err := Marshal(tagged)
	if (err != nil) != (stdErr != nil) || string(got) != string(want) {
		t.Fatalf("format:unix = %s, %v; encoding/json/v2 = %s, %v", got, err, want, stdErr)
	}
}

func TestJSONNumberPrecision(t *testing.T) {
	const digits = "9007199254740993"
	var integer int64
	if err := Unmarshal([]byte(digits), &integer); err != nil || integer != 9007199254740993 {
		t.Fatalf("int64 = %d, %v", integer, err)
	}
	var raw jsontext.Value
	if err := Unmarshal([]byte(digits), &raw); err != nil {
		t.Fatal(err)
	}
	for _, exact := range []any{integer, raw} {
		data, err := Marshal(exact)
		if err != nil || string(data) != digits {
			t.Fatalf("Marshal(%T) = %s, %v", exact, data, err)
		}
	}
	var generic any
	if err := Unmarshal([]byte(digits), &generic); err != nil || generic != float64(9007199254740992) {
		t.Fatalf("any = %T(%v), %v", generic, generic, err)
	}
}
