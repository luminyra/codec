package fields

import (
	"reflect"
	"slices"
	"testing"
)

var (
	promoting = Spec{Tag: "x", Promote: func(reflect.Type) bool { return true }}
	flat      = Spec{Tag: "x"}
	dashed    = Spec{Tag: "x", DashOptions: true}
)

type Inner struct {
	A int `x:"a"`
	B int `x:"b,omitempty"`
}

type other struct {
	A int `x:"a"`
	c int
}

type row struct {
	Inner
	other
	B      int `x:"b"`
	Skip   int `x:"-"`
	Dash   int `x:"-,opt"`
	Plain  int
	hidden int
	Dup1   int `x:"dup"`
	Dup2   int `x:"dup"`
}

func names(fs []*Field) []string {
	var out []string
	for _, f := range fs {
		out = append(out, f.Name)
	}
	return out
}

func TestPromotingSpec(t *testing.T) {
	s := Of(reflect.TypeFor[row](), &promoting)
	if got := names(s.Sorted); !slices.Equal(got, []string{"Plain", "a", "b", "dup"}) {
		t.Fatalf("names = %v", got)
	}
	// The direct b shadows the promoted one; the two promoted a tie.
	if b := s.ByName["b"]; b.Ambiguous || !slices.Equal(b.Index, []int{2}) || b.Has("omitempty") {
		t.Errorf("b = %+v", b)
	}
	if a := s.ByName["a"]; !a.Ambiguous || !slices.Equal(a.Index, []int{0, 0}) {
		t.Errorf("a = %+v, want the first promoted field marked ambiguous", a)
	}
	if d := s.ByName["dup"]; !d.Ambiguous || d.Field.Name != "Dup2" {
		t.Errorf("dup = %+v, want the last field marked ambiguous", d)
	}
	if !s.Private || !s.Ignored {
		t.Errorf("private %v, ignored %v", s.Private, s.Ignored)
	}
	if len(s.List) != 4 || s.List[0].Name != "b" || s.List[3].Field.Name != "Dup2" {
		t.Errorf("list = %+v", s.List)
	}
	if Of(reflect.TypeFor[row](), &promoting) != s {
		t.Error("result is not cached")
	}
}

func TestFlatSpecs(t *testing.T) {
	s := Of(reflect.TypeFor[row](), &flat)
	if got := names(s.Sorted); !slices.Equal(got, []string{"Inner", "Plain", "b", "dup"}) {
		t.Fatalf("flat names = %v", got)
	}
	if s.Private != true || len(s.ByName["Inner"].Index) != 1 {
		t.Errorf("flat = %+v", s)
	}
	d := Of(reflect.TypeFor[row](), &dashed)
	if f, ok := d.ByName["-"]; !ok || f.Field.Name != "Dash" || !f.Has("opt") {
		t.Fatalf("dash with options = %+v, %v", f, ok)
	}
	if _, ok := Of(reflect.TypeFor[row](), &flat).ByName["-"]; ok {
		t.Error("a dash with options named a field without DashOptions")
	}
}
