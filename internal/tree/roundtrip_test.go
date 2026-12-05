package tree_test

import (
	"reflect"
	"strings"
	"testing"
	"time"
)

func TestLayeredMaps(t *testing.T) {
	for _, codec := range formats {
		t.Run(codec.name, func(t *testing.T) {
			earlier := map[string]any{
				"nested": map[string]any{"one": "keep", "two": "old"},
				"typed":  map[string]string{"a": "keep"},
				"list":   []any{"old"},
			}
			override := map[string]any{
				"nested": map[string]string{"two": "new"},
				"typed":  map[string]string{"b": "new"},
				"list":   []string{"new"},
			}
			data, err := codec.marshal(override)
			if err != nil {
				t.Fatal(err)
			}
			var cfg any = earlier
			if err := codec.unmarshal(data, &cfg); err != nil {
				t.Fatal(err)
			}
			want := map[string]any{
				"nested": map[string]any{"one": "keep", "two": "new"},
				"typed":  map[string]string{"a": "keep", "b": "new"},
				"list":   []any{"new"},
			}
			if !reflect.DeepEqual(cfg, want) {
				t.Fatalf("layered configuration = %#v, want %#v", cfg, want)
			}
		})
	}
}

func TestLossyNumericConversions(t *testing.T) {
	type f32 struct{ Value float32 }
	type f64 struct{ Value float64 }
	for _, codec := range formats {
		t.Run(codec.name, func(t *testing.T) {
			for _, tc := range []struct {
				literal string
				target  any
				ok      bool
			}{
				{"9007199254740993", &f64{}, false},
				{"9007199254740994", &f64{}, true},
				{"9223372036854775807", &f64{}, false},
				{"-9223372036854775808", &f64{}, true},
				{"16777217", &f32{}, false},
				{"16777218", &f32{}, true},
				{"1e-50", &f32{}, false},
				{"1e-45", &f32{}, true},
				{"1e-999", &f64{}, false},
				{"-0e-999", &f64{}, true},
			} {
				t.Run(tc.literal, func(t *testing.T) {
					doc := "Value = " + tc.literal
					if codec.name == "yaml" {
						doc = "Value: " + tc.literal
					}
					err := codec.unmarshal([]byte(doc), tc.target)
					if (err == nil) != tc.ok || err != nil && !strings.Contains(err.Error(), "line 1") {
						t.Fatalf("Unmarshal(%q): %v", doc, err)
					}
				})
			}
		})
	}
}

func TestTimeOffsetsRoundTrip(t *testing.T) {
	for _, codec := range formats {
		t.Run(codec.name, func(t *testing.T) {
			input := struct{ When time.Time }{When: time.Unix(0, 123).In(time.FixedZone("", -61))}
			if data, err := codec.marshal(input); data != nil || err == nil || !strings.Contains(err.Error(), "When") {
				t.Fatalf("sub-minute offset: got %q, %v", data, err)
			}
			input.When = input.When.UTC()
			data, err := codec.marshal(input)
			if err != nil {
				t.Fatal(err)
			}
			var got struct{ When time.Time }
			if err := codec.unmarshal(data, &got); err != nil || !got.When.Equal(input.When) {
				t.Fatalf("UTC round trip: %v, %v", got.When, err)
			}
			for _, offset := range []string{"+05:60", "-24:00"} {
				b, err := codec.marshal(map[string]string{"When": "2024-12-31T10:59:01" + offset})
				if err != nil {
					t.Fatal(err)
				}
				if err := codec.unmarshal(b, &got); err == nil || !got.When.Equal(input.When) {
					t.Fatalf("offset %s: time = %v, error = %v", offset, got.When, err)
				}
			}
		})
	}
}
