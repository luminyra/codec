package tree_test

import (
	"errors"
	"fmt"
	"reflect"
	"strings"
	"testing"

	"github.com/luminyra/codec/internal/tree"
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

// nestedLists returns levels lists, each holding the next.
func nestedLists(levels int) any {
	var v any = []any{}
	for range levels - 1 {
		v = []any{v}
	}
	return v
}

func TestNestingLimit(t *testing.T) {
	for _, codec := range formats {
		t.Run(codec.name, func(t *testing.T) {
			// The root table is one level, so the value under x has the rest.
			data, err := codec.marshal(map[string]any{"x": nestedLists(512)})
			if err != nil {
				t.Fatalf("512 levels: %v", err)
			}
			var got map[string]any
			if err := codec.unmarshal(data, &got); err != nil {
				t.Fatalf("decode 512 levels: %v", err)
			}
			if _, err := codec.marshal(map[string]any{"x": nestedLists(513)}); err == nil || !strings.Contains(err.Error(), "nesting exceeds 512 levels") {
				t.Fatalf("513 levels: %v", err)
			}
		})
	}
}

func TestDecodeNestingLimit(t *testing.T) {
	deep := func(levels int) *tree.Node {
		n := &tree.Node{Kind: tree.Scalar, Line: 1, Value: int64(1)}
		for range levels {
			n = &tree.Node{Kind: tree.List, Line: 1, Items: []*tree.Node{n}}
		}
		return n
	}
	var generic any
	if err := tree.Decode(deep(512), &generic, "toml", nil, 0); err != nil {
		t.Fatalf("512 levels into any: %v", err)
	}
	var typed [][][]int
	if err := tree.Decode(deep(3), &typed, "toml", nil, 0); err != nil || typed[0][0][0] != 1 {
		t.Fatalf("got %v, %v", typed, err)
	}
	for _, dst := range []any{&generic, new([]any)} {
		err := tree.Decode(deep(10_000), dst, "toml", nil, 0)
		if err == nil || !strings.Contains(err.Error(), "nesting exceeds 512 levels") {
			t.Fatalf("10,000 levels into %T: %v", dst, err)
		}
		// The path is rendered once, for the error.
		if !strings.Contains(err.Error(), strings.Repeat("[0]", 512)) {
			t.Fatalf("error lacks the path: %.80s", err)
		}
	}
	// A self-referential pointer type is bounded too.
	type ptr *ptr
	var p ptr
	if err := tree.Decode(deep(0), &p, "toml", nil, 0); err == nil {
		t.Fatal("decoded through an endless pointer type")
	}
	// Paths are built only for errors: a valid deep document allocates
	// little more than the values it produces.
	doc := deep(512)
	allocs := testing.AllocsPerRun(5, func() {
		var v any
		if err := tree.Decode(doc, &v, "toml", nil, 0); err != nil {
			t.Fatal(err)
		}
	})
	if allocs > 2000 {
		t.Fatalf("%v allocations for 512 levels", allocs)
	}
}
