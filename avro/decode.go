package avro

import (
	"errors"
	"fmt"
	"io"
	"math"
	"slices"
	"time"

	"github.com/luminyra/codec/internal/limit"
)

// defaultMaxCollection bounds the items of an array whose items may occupy
// zero bytes, so a few bytes of input cannot demand an arbitrarily large
// allocation or loop. Other arrays and maps are bounded by the input, since
// each item or key occupies at least one byte.
const defaultMaxCollection = 10_000

// unionValue is the generic representation of a union datum: the index of the
// reader branch and the value decoded for it.
type unionValue struct {
	index int
	value any
}

// promotable reports whether data written as w can be read as r.
func promotable(w, r kind) bool {
	switch w {
	case kindInt:
		return r == kindLong || r == kindFloat || r == kindDouble
	case kindLong:
		return r == kindFloat || r == kindDouble
	case kindFloat:
		return r == kindDouble
	case kindString:
		return r == kindBytes
	case kindBytes:
		return r == kindString
	}
	return false
}

func namesMatch(w, r *schema) bool {
	if shortName(w.name) == shortName(r.name) {
		return true
	}
	return slices.ContainsFunc(r.aliases, func(a string) bool { return a == w.name || shortName(a) == shortName(w.name) })
}

// matches reports whether reader schema r is a candidate for writer schema w,
// which decides the branch a union resolves to.
func matches(w, r *schema) bool {
	if w.kind != r.kind {
		return promotable(w.kind, r.kind)
	}
	switch w.kind {
	case kindRecord, kindEnum:
		return namesMatch(w, r)
	case kindFixed:
		return namesMatch(w, r) && w.size == r.size
	}
	return true
}

// readerBranch selects the branch of reader union r that resolves writer
// schema w. A branch of the same type, and for named types the same full
// name, wins over an earlier branch that matches only by promotion, short
// name or alias, as in the Java implementation, so data written as b.Foo is
// not read as a.Foo and a long is not promoted when the union has a long.
func readerBranch(w, r *schema) (int, bool) {
	for i, b := range r.branches {
		if w.kind == b.kind && w.name == b.name && w.size == b.size {
			return i, true
		}
	}
	for i, b := range r.branches {
		if matches(w, b) {
			return i, true
		}
	}
	return 0, false
}

func readerField(r *schema, name string) *field {
	for _, f := range r.fields {
		if f.name == name || slices.Contains(f.aliases, name) {
			return f
		}
	}
	return nil
}

func writerField(w *schema, rf *field) *field {
	for _, f := range w.fields {
		if f.name == rf.name || slices.Contains(rf.aliases, f.name) {
			return f
		}
	}
	return nil
}

// checked remembers the pairs of schemas that compatible has looked at, so
// that schemas which refer to themselves end and shared ones are read once.
// A pair counts as compatible from the start of its check, which is what
// makes recursion end. If it then fails, the pairs that passed since may have
// passed only for that reason and are forgotten; a failure always holds.
type checked struct {
	results map[[2]*schema]error
	passed  [][2]*schema // those with a nil result, in order
}

// compatible checks at construction time that every datum written with w can
// be read as r. A writer union needs only one resolvable branch: data in other
// branches fails when it is decoded, as the specification describes.
func compatible(w, r *schema, seen *checked) (err error) {
	pair := [2]*schema{w, r}
	if err, ok := seen.results[pair]; ok {
		return err
	}
	seen.results[pair] = nil
	start := len(seen.passed)
	seen.passed = append(seen.passed, pair)
	defer func() {
		if err == nil {
			return
		}
		for _, p := range seen.passed[start:] {
			delete(seen.results, p)
		}
		seen.passed = seen.passed[:start]
		seen.results[pair] = err
	}()
	if w.kind == kindUnion {
		var errs []error
		for _, b := range w.branches {
			err := compatible(b, r, seen)
			if err == nil {
				return nil
			}
			errs = append(errs, err)
		}
		return errors.Join(errs...)
	}
	if r.kind == kindUnion {
		i, ok := readerBranch(w, r)
		if !ok {
			return fmt.Errorf("no branch of the reader union accepts %s", w.display())
		}
		return compatible(w, r.branches[i], seen)
	}
	if !matches(w, r) {
		return fmt.Errorf("writer %s cannot be read as %s", w.display(), r.display())
	}
	switch r.kind {
	case kindRecord:
		for _, rf := range r.fields {
			wf := writerField(w, rf)
			if wf == nil {
				if rf.def.IsNone() {
					return fmt.Errorf("reader field %s.%s has no default and is missing from the writer", r.name, rf.name)
				}
				continue
			}
			if err := compatible(wf.typ, rf.typ, seen); err != nil {
				return fmt.Errorf("field %s.%s: %w", r.name, rf.name, err)
			}
		}
	case kindArray:
		return compatible(w.items, r.items, seen)
	case kindMap:
		return compatible(w.values, r.values, seen)
	}
	return nil
}

type decoder struct {
	data          []byte
	pos           int
	maxCollection int // items of an array of zero-width items
	// tree bounds the generic values read builds before they are assigned.
	// A record of one boolean is a byte of input but a map in memory, so
	// without it a dense array of small records grows hundreds of times
	// larger than its encoding.
	tree limit.Budget
}

// Estimated heap bytes of the generic values, charged before they are built.
// They follow the Go runtime closely enough to bound amplification; exact
// accounting is not the goal.
const (
	costMapHeader = 48 // a map's header
	costMapSlot   = 33 // a string key, an any value and a control byte
	costItem      = 32 // an array item, allowing for append's growth
	costBoxed     = 16 // a number or union stored in an any
)

// charge takes n estimated bytes from the tree budget.
func (d *decoder) charge(n uint64) error {
	if n > math.MaxInt {
		return limit.ErrExceeded
	}
	return d.tree.Charge(int(n), 1)
}

// chargeMap charges a map of n entries, whose slots come in groups of eight.
func (d *decoder) chargeMap(n int64) error {
	return d.charge(costMapHeader + uint64((n+7)/8*8)*costMapSlot)
}

var (
	errTruncated = fmt.Errorf("avro: %w", io.ErrUnexpectedEOF)
	errDepth     = fmt.Errorf("avro: nesting exceeds %d levels", limit.MaxDepth)
)

func (d *decoder) remaining() int { return len(d.data) - d.pos }

func (d *decoder) long() (int64, error) {
	var u uint64
	for shift := uint(0); shift < 70; shift += 7 {
		if d.pos >= len(d.data) {
			return 0, errTruncated
		}
		b := d.data[d.pos]
		d.pos++
		if shift == 63 && b > 1 {
			return 0, errors.New("avro: varint overflows 64 bits")
		}
		u |= uint64(b&0x7f) << shift
		if b < 0x80 {
			return int64(u>>1) ^ -int64(u&1), nil
		}
	}
	return 0, errors.New("avro: varint overflows 64 bits")
}

func (d *decoder) int() (int32, error) {
	v, err := d.long()
	if err == nil && v != int64(int32(v)) {
		err = fmt.Errorf("avro: int %d out of range", v)
	}
	return int32(v), err
}

func (d *decoder) fixed(n int) ([]byte, error) {
	if n < 0 || n > d.remaining() {
		return nil, errTruncated
	}
	b := d.data[d.pos : d.pos+n : d.pos+n]
	d.pos += n
	return b, nil
}

func (d *decoder) bytes() ([]byte, error) {
	n, err := d.long()
	if err != nil {
		return nil, err
	}
	if n < 0 || n > int64(d.remaining()) {
		return nil, errTruncated
	}
	return d.fixed(int(n))
}

// blockCount reads the item count of the next array or map block. A negative
// count is followed by the block's size in bytes, which is not needed here.
func (d *decoder) blockCount() (int64, error) {
	n, err := d.long()
	if err != nil || n >= 0 {
		return n, err
	}
	if n == math.MinInt64 {
		return 0, errors.New("avro: invalid block count")
	}
	if _, err := d.long(); err != nil {
		return 0, err
	}
	return -n, nil
}

// zeroWidth reports whether a datum of s may occupy no bytes.
func zeroWidth(s *schema, seen map[*schema]bool) bool {
	switch s.kind {
	case kindNull:
		return true
	case kindFixed:
		return s.size == 0
	case kindRecord:
		if seen[s] {
			return false
		}
		seen[s] = true
		for _, f := range s.fields {
			if !zeroWidth(f.typ, seen) {
				return false
			}
		}
		return true
	}
	return false
}

// Every int32 millisecond value fits in a Duration. Long microseconds
// require a range check before converting, including schema defaults.
func validMicros(n int64) bool {
	return n >= math.MinInt64/int64(time.Microsecond) && n <= math.MaxInt64/int64(time.Microsecond)
}

// read decodes one datum written with w and resolves it to the generic
// representation of reader schema r. Depth counts the enclosing records,
// arrays and maps.
func (d *decoder) read(w, r *schema, depth int) (any, error) {
	if depth > limit.MaxDepth {
		return nil, errDepth
	}
	if w.kind == kindUnion {
		i, err := d.long()
		if err != nil {
			return nil, err
		}
		if i < 0 || i >= int64(len(w.branches)) {
			return nil, fmt.Errorf("avro: union branch %d out of range", i)
		}
		if err := d.charge(costBoxed * 2); err != nil {
			return nil, err
		}
		if r == w {
			// Without a reader schema the writer's branch is the answer;
			// resolving it again could pick an earlier promotable branch.
			b := w.branches[i]
			v, err := d.read(b, b, depth)
			return unionValue{int(i), v}, err
		}
		w = w.branches[i]
	}
	if r.kind == kindUnion {
		i, ok := readerBranch(w, r)
		if !ok {
			return nil, fmt.Errorf("avro: no branch of the reader union accepts %s", w.display())
		}
		if err := d.charge(costBoxed * 2); err != nil {
			return nil, err
		}
		v, err := d.read(w, r.branches[i], depth)
		return unionValue{i, v}, err
	}
	if !matches(w, r) {
		return nil, fmt.Errorf("avro: writer %s cannot be read as %s", w.display(), r.display())
	}
	switch w.kind {
	case kindInt, kindLong, kindFloat, kindDouble:
		if err := d.charge(costBoxed); err != nil {
			return nil, err
		}
	}
	switch w.kind {
	case kindNull:
		return nil, nil
	case kindBoolean:
		b, err := d.fixed(1)
		if err != nil {
			return nil, err
		}
		if b[0] > 1 {
			return nil, fmt.Errorf("avro: invalid boolean byte %#x", b[0])
		}
		return b[0] == 1, nil
	case kindInt:
		v, err := d.int()
		return promote(int64(v), r.kind), err
	case kindLong:
		v, err := d.long()
		if r.logical == "time-micros" && !validMicros(v) {
			return nil, errors.New("avro: time-micros overflows time.Duration")
		}
		return promote(v, r.kind), err
	case kindFloat:
		b, err := d.fixed(4)
		if err != nil {
			return nil, err
		}
		f := math.Float32frombits(uint32(b[0]) | uint32(b[1])<<8 | uint32(b[2])<<16 | uint32(b[3])<<24)
		if r.kind == kindDouble {
			return float64(f), nil
		}
		return f, nil
	case kindDouble:
		b, err := d.fixed(8)
		if err != nil {
			return nil, err
		}
		var u uint64
		for i := 7; i >= 0; i-- {
			u = u<<8 | uint64(b[i])
		}
		return math.Float64frombits(u), nil
	case kindBytes, kindString:
		b, err := d.bytes()
		if err != nil {
			return nil, err
		}
		if err := d.charge(costBoxed + uint64(len(b))); err != nil {
			return nil, err
		}
		if r.kind == kindString {
			return string(b), nil
		}
		return slices.Clone(b), nil
	case kindFixed:
		if err := d.charge(costBoxed + uint64(w.size)); err != nil {
			return nil, err
		}
		b, err := d.fixed(w.size)
		return slices.Clone(b), err
	case kindEnum:
		i, err := d.int()
		if err != nil {
			return nil, err
		}
		if i < 0 || int(i) >= len(w.symbols) {
			return nil, fmt.Errorf("avro: enum index %d out of range", i)
		}
		sym := w.symbols[i]
		if slices.Contains(r.symbols, sym) {
			return sym, nil
		}
		if r.enumDef != "" {
			return r.enumDef, nil
		}
		return nil, fmt.Errorf("avro: enum %s has no symbol %s", r.name, sym)
	case kindRecord:
		if err := d.chargeMap(int64(len(r.fields))); err != nil {
			return nil, err
		}
		out := make(map[string]any, len(r.fields))
		for _, wf := range w.fields {
			rf := readerField(r, wf.name)
			target := wf.typ
			if rf != nil {
				target = rf.typ
			}
			v, err := d.read(wf.typ, target, depth+1)
			if err != nil {
				return nil, inField(err, w.name, wf.name, d.pos)
			}
			if rf != nil {
				out[rf.name] = v
			}
		}
		for _, rf := range r.fields {
			if _, ok := out[rf.name]; !ok {
				def, ok := rf.def.Get()
				if !ok {
					return nil, fmt.Errorf("avro: field %s.%s is missing and has no default", r.name, rf.name)
				}
				out[rf.name] = def
			}
		}
		return out, nil
	case kindArray:
		limit := int64(-1)
		if zeroWidth(w.items, map[*schema]bool{}) {
			limit = int64(d.maxCollection)
		}
		var out []any
		for {
			n, err := d.blockCount()
			if err != nil {
				return nil, err
			}
			if n == 0 {
				return out, nil
			}
			if limit < 0 && n > int64(d.remaining()) {
				return nil, fmt.Errorf("avro: array block of %d items exceeds the input", n)
			}
			if limit >= 0 && n > limit-int64(len(out)) {
				return nil, fmt.Errorf("avro: array of zero-width items exceeds the limit of %d items", limit)
			}
			if err := d.charge(uint64(n) * costItem); err != nil {
				return nil, err
			}
			for range n {
				v, err := d.read(w.items, r.items, depth+1)
				if err != nil {
					return nil, err
				}
				out = append(out, v)
			}
		}
	case kindMap:
		out := map[string]any{}
		for {
			n, err := d.blockCount()
			if err != nil {
				return nil, err
			}
			if n == 0 {
				return out, nil
			}
			if n > int64(d.remaining()) {
				return nil, fmt.Errorf("avro: map block of %d entries exceeds the input", n)
			}
			if err := d.chargeMap(n); err != nil {
				return nil, err
			}
			for range n {
				k, err := d.bytes()
				if err != nil {
					return nil, err
				}
				v, err := d.read(w.values, r.values, depth+1)
				if err != nil {
					return nil, err
				}
				out[string(k)] = v
			}
		}
	}
	return nil, fmt.Errorf("avro: unsupported schema %s", w.display())
}

func promote(v int64, k kind) any {
	switch k {
	case kindInt:
		return int32(v)
	case kindFloat:
		return float32(v)
	case kindDouble:
		return float64(v)
	}
	return v
}
