package tree_test

import (
	"bytes"
	"net/url"
	"strings"
	"testing"
)

func TestMarshalConflictingFields(t *testing.T) {
	type direct struct {
		Read, Write string `toml:"path" yaml:"path"`
	}
	type left struct{ Timeout int }
	type right struct{ Timeout int }
	type pair struct {
		left
		right
	}
	type deep struct{ pair }

	for _, codec := range formats {
		t.Run(codec.name, func(t *testing.T) {
			for _, tt := range []struct {
				name string
				cfg  any
				key  string
			}{
				{"direct tags", direct{"R", "W"}, "path"},
				{"embedded siblings", pair{left{1}, right{2}}, "Timeout"},
				{"promoted conflict", deep{pair{left{1}, right{2}}}, "Timeout"},
			} {
				t.Run(tt.name, func(t *testing.T) {
					data, err := codec.marshal(map[string]any{"cfg": tt.cfg})
					if data != nil || err == nil || !strings.Contains(err.Error(), tt.key) || !strings.Contains(err.Error(), "cfg") {
						t.Fatalf("Marshal = %q, %v; want error naming cfg and %s", data, err, tt.key)
					}
				})
			}

			// A shallower field still wins, even when the deeper fields conflict.
			type override struct {
				pair
				Timeout int
			}
			want := override{Timeout: 3}
			data, err := codec.marshal(want)
			if err != nil {
				t.Fatal(err)
			}
			var got override
			if err := codec.unmarshal(data, &got); err != nil || got != want {
				t.Fatalf("round trip = %+v, %v; want %+v", got, err, want)
			}

			// Preserve Decode's existing choice for conflicting Go fields.
			var siblings pair
			if err := codec.unmarshal(data, &siblings); err != nil || siblings != (pair{left: left{3}}) {
				t.Fatalf("decode promoted fields = %+v, %v", siblings, err)
			}
			data, err = codec.marshal(map[string]string{"path": "file"})
			if err != nil {
				t.Fatal(err)
			}
			var tagged direct
			if err := codec.unmarshal(data, &tagged); err != nil || tagged != (direct{Write: "file"}) {
				t.Fatalf("decode direct fields = %+v, %v", tagged, err)
			}
		})
	}
}

func TestMarshalOpaqueAndEmptyStructs(t *testing.T) {
	type marker struct{}
	type ignored struct {
		Secret string `yaml:"-" toml:"-"`
	}
	type optional struct {
		Name string `yaml:",omitempty" toml:",omitempty"`
	}
	for _, codec := range formats {
		t.Run(codec.name, func(t *testing.T) {
			type private struct {
				marker
				content string
			}
			for _, v := range []any{url.UserPassword("user", "password"), bytes.NewBufferString("data"), private{content: "data"}} {
				data, err := codec.marshal(map[string]any{"value": v})
				if data != nil || err == nil || !strings.Contains(err.Error(), "value") || !strings.Contains(err.Error(), "no exported fields") {
					t.Fatalf("Marshal(%T) = %q, %v; want opaque field error", v, data, err)
				}
			}
			for _, v := range []any{marker{}, struct{ marker }{}, ignored{"secret"}, struct{ ignored }{}, optional{}} {
				data, err := codec.marshal(v)
				if err != nil {
					t.Fatalf("Marshal(%T): %v", v, err)
				}
				var got map[string]any
				if err := codec.unmarshal(data, &got); err != nil || got == nil || len(got) != 0 {
					t.Fatalf("Marshal(%T) round trip = %#v, %v; want empty map", v, got, err)
				}
			}
		})
	}
}
