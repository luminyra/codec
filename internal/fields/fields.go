// Package fields resolves the serialized fields of Go struct types from
// their tags, the one implementation behind every format of the module.
//
// A tag holds a name and comma-separated options, as in `json:"id,omitempty"`.
// An empty name keeps the Go field name and "-" skips the field. Unexported
// fields are skipped. A Spec chooses the tag key and which untagged embedded
// structs promote their fields, and the result follows Go's selector rules:
// the shallowest field of a name wins, and fields that tie at that depth are
// marked ambiguous for the format to reject or resolve. Results are cached
// per type and Spec.
package fields

import (
	"reflect"
	"slices"
	"strings"
	"sync"
)

// Spec describes the tag rules of one format. Formats declare a Spec as a
// package-level variable and pass its address, since it holds the cache.
type Spec struct {
	// Tag is the struct tag key, such as "yaml".
	Tag string
	// Promote reports whether an untagged embedded struct of type t promotes
	// its fields instead of being one field. Nil promotes none.
	Promote func(t reflect.Type) bool
	// DashOptions makes a "-" name followed by options, such as "-,date", the
	// name of a field instead of skipping it.
	DashOptions bool

	cache sync.Map // reflect.Type -> *Set
}

// Field is a serialized struct field.
type Field struct {
	Name    string
	Index   []int    // for reflect.Value.FieldByIndex
	Options []string // the tag options after the name
	Field   reflect.StructField
	// Ambiguous reports that another field of the same name has the same
	// depth, so either could be meant. Index then holds the field that
	// decoding has always used: the last of one struct, or the first
	// promoted one.
	Ambiguous bool
}

// Has reports whether the tag lists option.
func (f *Field) Has(option string) bool { return slices.Contains(f.Options, option) }

// Set is the resolved fields of a struct type. It is shared and must not be
// modified.
type Set struct {
	// List holds the fields declared directly in the struct, in order,
	// without promoted fields. Only ByName marks fields Ambiguous.
	List []Field
	// ByName holds the selected field of each name, including promoted ones.
	ByName map[string]*Field
	// Sorted holds the fields of ByName ordered by name.
	Sorted []*Field
	// Private reports unexported fields that were skipped, also in promoted
	// structs; Ignored reports fields skipped by a "-" tag.
	Private, Ignored bool
}

// Of returns the fields of struct type t under spec.
func Of(t reflect.Type, spec *Spec) *Set {
	if cached, ok := spec.cache.Load(t); ok {
		return cached.(*Set)
	}
	s := resolve(t, spec)
	s.Sorted = make([]*Field, 0, len(s.ByName))
	for _, f := range s.ByName {
		s.Sorted = append(s.Sorted, f)
	}
	slices.SortFunc(s.Sorted, func(a, b *Field) int { return strings.Compare(a.Name, b.Name) })
	actual, _ := spec.cache.LoadOrStore(t, s)
	return actual.(*Set)
}

func resolve(t reflect.Type, spec *Spec) *Set {
	s := &Set{ByName: map[string]*Field{}}
	var embedded []reflect.StructField
	for sf := range t.Fields() {
		tag := strings.Split(sf.Tag.Get(spec.Tag), ",")
		name, options := tag[0], tag[1:]
		switch {
		case name == "-" && (len(options) == 0 || !spec.DashOptions):
			s.Ignored = true
			continue
		case sf.Anonymous && name == "" && sf.Type.Kind() == reflect.Struct && spec.Promote != nil && spec.Promote(sf.Type):
			embedded = append(embedded, sf)
			continue
		case !sf.IsExported():
			s.Private = true
			continue
		case name == "":
			name = sf.Name
		}
		f := Field{Name: name, Index: sf.Index, Options: options, Field: sf}
		s.List = append(s.List, f)
		// A later field of the same name in the same struct is selected,
		// marked ambiguous.
		_, duplicate := s.ByName[name]
		f.Ambiguous = duplicate
		s.ByName[name] = &f
	}
	for _, sf := range embedded {
		promoted := resolve(sf.Type, spec)
		s.Private = s.Private || promoted.Private
		s.Ignored = s.Ignored || promoted.Ignored
		for name, field := range promoted.ByName {
			old, ok := s.ByName[name]
			depth := len(field.Index) + 1
			switch {
			case !ok || depth < len(old.Index):
				f := *field
				f.Index = append(sf.Index[:len(sf.Index):len(sf.Index)], field.Index...)
				s.ByName[name] = &f
			case depth == len(old.Index):
				f := *old
				f.Ambiguous = true
				s.ByName[name] = &f
			}
		}
	}
	return s
}
