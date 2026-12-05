package tree_test

import (
	"errors"
	"fmt"
	"reflect"
	"strings"
	"testing"

	"github.com/luminyra/codec/toml"
	"github.com/luminyra/codec/yaml"
)

type port int

var errNegativePort = errors.New("negative port")

func (p *port) MarshalText() ([]byte, error) {
	if *p < 0 {
		return nil, errNegativePort
	}
	return fmt.Appendf(nil, "port-%d", *p), nil
}

func (p *port) UnmarshalText(text []byte) error {
	_, err := fmt.Sscanf(string(text), "port-%d", p)
	return err
}

// These cases exercise the Go type mapping shared by TOML and YAML.
var formats = []struct {
	name      string
	marshal   func(any) ([]byte, error)
	unmarshal func([]byte, any) error
}{
	{"toml", toml.Marshal, toml.Unmarshal},
	{"yaml", yaml.Marshal, yaml.Unmarshal},
}

func TestMarshalPointerTextAndArrays(t *testing.T) {
	type config struct {
		Primary port
		Ports   [2]port
		Extra   map[string]port
	}
	want := config{Primary: 80, Ports: [2]port{443, 8443}, Extra: map[string]port{"admin": 9090}}
	for _, codec := range formats {
		t.Run(codec.name, func(t *testing.T) {
			for _, input := range []any{want, &want} {
				data, err := codec.marshal(input)
				if err != nil {
					t.Fatal(err)
				}
				if !strings.Contains(string(data), "port-9090") {
					t.Fatalf("map entry did not use MarshalText: %s", data)
				}
				var got config
				if err := codec.unmarshal(data, &got); err != nil || !reflect.DeepEqual(got, want) {
					t.Fatalf("round trip = %+v, %v", got, err)
				}
				var wrong struct {
					Primary port
					Ports   [1]port
					Extra   map[string]port
				}
				if err := codec.unmarshal(data, &wrong); err == nil || !strings.Contains(err.Error(), "Ports") {
					t.Fatalf("wrong array length: %v", err)
				}
			}
			_, err := codec.marshal(map[string][]port{"ports": {-1}})
			if !errors.Is(err, errNegativePort) || !strings.Contains(err.Error(), "ports") {
				t.Fatalf("expected field context and original MarshalText error, got %v", err)
			}
		})
	}
}

func TestMarshalSharedAndCyclicReferences(t *testing.T) {
	type link struct{ Next *link }
	p := &link{}
	p.Next = p
	list := make([]any, 1)
	list[0] = list
	for _, codec := range formats {
		t.Run(codec.name, func(t *testing.T) {
			for _, value := range []any{p, list} {
				if data, err := codec.marshal(value); data != nil || err == nil || !strings.Contains(err.Error(), "cycle") {
					t.Fatalf("cycle: data = %q, err = %v", data, err)
				}
			}
			// The inner slice shares its first element with the outer slice.
			// Its empty view cannot contain a reference back to the parent.
			items := make([]any, 1)
			items[0] = items[:0]
			data, err := codec.marshal(map[string]any{"left": items, "right": items})
			if err != nil {
				t.Fatal(err)
			}
			var got map[string]any
			want := map[string]any{"left": []any{[]any{}}, "right": []any{[]any{}}}
			if err := codec.unmarshal(data, &got); err != nil || !reflect.DeepEqual(got, want) {
				t.Fatalf("shared references decoded as %#v, %v", got, err)
			}
		})
	}
}
