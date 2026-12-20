package parquet

import (
	"encoding/binary"
	"errors"
	"fmt"
	"math"

	"github.com/luminyra/codec/internal/limit"
)

// Thrift compact protocol type identifiers.
const (
	tTrue   = 1
	tFalse  = 2
	tByte   = 3
	tI16    = 4
	tI32    = 5
	tI64    = 6
	tDouble = 7
	tBinary = 8
	tList   = 9
	tSet    = 10
	tMap    = 11
	tStruct = 12
)

// thriftWriter appends Thrift compact protocol structs.
type thriftWriter struct {
	buf  []byte
	last []int16 // previous field ID of each open struct
}

func (w *thriftWriter) varint(u uint64) { w.buf = binary.AppendUvarint(w.buf, u) }

func zigzag(v int64) uint64 { return uint64(v<<1) ^ uint64(v>>63) }

func (w *thriftWriter) field(id int16, typ byte) {
	top := &w.last[len(w.last)-1]
	if delta := id - *top; delta > 0 && delta <= 15 {
		w.buf = append(w.buf, byte(delta)<<4|typ)
	} else {
		w.buf = append(w.buf, typ)
		w.varint(zigzag(int64(id)))
	}
	*top = id
}

func (w *thriftWriter) begin()               { w.last = append(w.last, 0) }
func (w *thriftWriter) end()                 { w.buf = append(w.buf, 0); w.last = w.last[:len(w.last)-1] }
func (w *thriftWriter) structField(id int16) { w.field(id, tStruct); w.begin() }

func (w *thriftWriter) i32(id int16, v int32) { w.field(id, tI32); w.varint(zigzag(int64(v))) }
func (w *thriftWriter) i64(id int16, v int64) { w.field(id, tI64); w.varint(zigzag(v)) }

func (w *thriftWriter) bool(id int16, v bool) {
	if v {
		w.field(id, tTrue)
	} else {
		w.field(id, tFalse)
	}
}

func (w *thriftWriter) binary(id int16, b []byte) {
	w.field(id, tBinary)
	w.varint(uint64(len(b)))
	w.buf = append(w.buf, b...)
}

func (w *thriftWriter) list(id int16, elem byte, n int) {
	w.field(id, tList)
	if n < 15 {
		w.buf = append(w.buf, byte(n)<<4|elem)
	} else {
		w.buf = append(w.buf, 0xf0|elem)
		w.varint(uint64(n))
	}
}

// tstruct is a decoded Thrift struct: field ID to value. Values are int64
// for integers, bool, float64, []byte for binary, tstruct and []any for lists.
type tstruct map[int16]any

func (s tstruct) i64(id int16) int64 { v, _ := s[id].(int64); return v }
func (s tstruct) i32(id int16) int32 { return int32(s.i64(id)) }
func (s tstruct) has(id int16) bool  { _, ok := s[id]; return ok }
func (s tstruct) str(id int16) string {
	b, _ := s[id].([]byte)
	return string(b)
}
func (s tstruct) sub(id int16) tstruct { v, _ := s[id].(tstruct); return v }
func (s tstruct) list(id int16) []any  { v, _ := s[id].([]any); return v }
func (s tstruct) boolean(id int16, def bool) bool {
	if v, ok := s[id].(bool); ok {
		return v
	}
	return def
}

var errThrift = errors.New("parquet: invalid metadata")

// thriftReader decodes Thrift compact protocol data without a schema.
type thriftReader struct {
	data  []byte
	pos   int
	depth int
	// budget bounds the estimated heap bytes of the decoded values. An
	// empty struct or a list item is one byte of input but a map or slot in
	// memory, so a footer of nothing else would otherwise grow far larger
	// than its encoding.
	budget limit.Budget
}

func newThriftReader(data []byte) thriftReader {
	return thriftReader{data: data, budget: limit.Destination(len(data), 0)}
}

// Estimated heap bytes of decoded metadata values.
const (
	costStruct = 48 // a struct's map header
	costField  = 40 // a struct field: a map slot and its boxed value
	costItem   = 16 // a list item
)

// charge takes count values of size bytes from the budget.
func (r *thriftReader) charge(count uint64, size uintptr) error {
	if count > math.MaxInt32 || r.budget.Charge(int(count), size) != nil {
		return fmt.Errorf("%w: metadata exceeds the allocation limit", errThrift)
	}
	return nil
}

// maxThriftDepth bounds nested structs, lists, sets and maps together.
// Parquet metadata nests a few levels; the bound is far below the shared
// limit.MaxDepth because no valid footer comes close to it.
const maxThriftDepth = 32

// nest enters a container value and returns the function that leaves it.
func (r *thriftReader) nest() (func(), error) {
	if r.depth++; r.depth > maxThriftDepth {
		r.depth--
		return nil, fmt.Errorf("%w: nesting exceeds %d levels", errThrift, maxThriftDepth)
	}
	return func() { r.depth-- }, nil
}

func (r *thriftReader) byte() (byte, error) {
	if r.pos >= len(r.data) {
		return 0, errThrift
	}
	b := r.data[r.pos]
	r.pos++
	return b, nil
}

func (r *thriftReader) uvarint() (uint64, error) {
	u, n := binary.Uvarint(r.data[r.pos:])
	if n <= 0 {
		return 0, errThrift
	}
	r.pos += n
	return u, nil
}

func (r *thriftReader) varint() (int64, error) {
	u, err := r.uvarint()
	return int64(u>>1) ^ -int64(u&1), err
}

func (r *thriftReader) readStruct() (tstruct, error) {
	leave, err := r.nest()
	if err != nil {
		return nil, err
	}
	defer leave()
	var s tstruct // allocated with the first field, so an empty struct costs nothing
	var id int16
	for {
		b, err := r.byte()
		if err != nil {
			return nil, err
		}
		if b == 0 {
			return s, nil
		}
		typ := b & 0x0f
		if delta := int16(b >> 4); delta != 0 {
			id += delta
		} else {
			v, err := r.varint()
			if err != nil || v != int64(int16(v)) {
				return nil, errThrift
			}
			id = int16(v)
		}
		if s == nil {
			if err := r.charge(1, costStruct); err != nil {
				return nil, err
			}
			s = tstruct{}
		}
		if err := r.charge(1, costField); err != nil {
			return nil, err
		}
		v, err := r.value(typ)
		if err != nil {
			return nil, err
		}
		s[id] = v
	}
}

func (r *thriftReader) value(typ byte) (any, error) {
	switch typ {
	case tTrue:
		return true, nil
	case tFalse:
		return false, nil
	case tByte:
		b, err := r.byte()
		return int64(int8(b)), err
	case tI16, tI32, tI64:
		return r.varint()
	case tDouble:
		if len(r.data)-r.pos < 8 {
			return nil, errThrift
		}
		v := math.Float64frombits(binary.LittleEndian.Uint64(r.data[r.pos:]))
		r.pos += 8
		return v, nil
	case tBinary:
		n, err := r.uvarint()
		if err != nil || n > uint64(len(r.data)-r.pos) {
			return nil, errThrift
		}
		b := r.data[r.pos : r.pos+int(n)]
		r.pos += int(n)
		return b, nil
	case tList, tSet:
		leave, err := r.nest()
		if err != nil {
			return nil, err
		}
		defer leave()
		h, err := r.byte()
		if err != nil {
			return nil, err
		}
		n, elem := uint64(h>>4), h&0x0f
		if n == 15 {
			if n, err = r.uvarint(); err != nil {
				return nil, err
			}
		}
		// Each element occupies at least one byte, except booleans in a list.
		if n > uint64(len(r.data)-r.pos) {
			return nil, errThrift
		}
		if err := r.charge(n+2, costItem); err != nil { // the items and the boxed slice
			return nil, err
		}
		out := make([]any, 0, n)
		for range n {
			var v any
			if elem == tTrue || elem == tFalse {
				b, err := r.byte()
				if err != nil {
					return nil, err
				}
				v = b == tTrue
			} else if v, err = r.value(elem); err != nil {
				return nil, err
			}
			out = append(out, v)
		}
		return out, nil
	case tMap:
		leave, err := r.nest()
		if err != nil {
			return nil, err
		}
		defer leave()
		n, err := r.uvarint()
		if err != nil || n > uint64(len(r.data)-r.pos) {
			return nil, errThrift
		}
		if n == 0 {
			return nil, nil
		}
		kinds, err := r.byte()
		if err != nil {
			return nil, err
		}
		for range n {
			if _, err := r.value(kinds >> 4); err != nil {
				return nil, err
			}
			if _, err := r.value(kinds & 0x0f); err != nil {
				return nil, err
			}
		}
		return nil, nil // maps are not used by the fields this package reads
	case tStruct:
		return r.readStruct()
	}
	return nil, fmt.Errorf("%w: unknown Thrift type %d", errThrift, typ)
}
