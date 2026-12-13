package msgpack

import (
	"bytes"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"math"
	"time"

	"github.com/luminyra/codec/internal/limit"
)

// The anonymous type lets callers construct and inspect extensions without a
// registration table. Type -1 is reserved for timestamps.
type extension = struct {
	Type int8
	Data []byte
}

// A MessagePack map key may itself be a map, array or binary value.
type pair struct{ key, value any }
type pairs []pair

type input []byte

func (in *input) take(n uint64) ([]byte, error) {
	if n > uint64(len(*in)) {
		return nil, io.ErrUnexpectedEOF
	}
	p := (*in)[:n]
	*in = (*in)[n:]
	return p, nil
}

func (in *input) number(width int) (uint64, error) {
	p, err := in.take(uint64(width))
	if err != nil {
		return 0, err
	}
	var n uint64
	for _, b := range p {
		n = n<<8 | uint64(b)
	}
	return n, nil
}

// Bound recursion independently of the Go stack for hostile input and cyclic
// Go values. Prefix lengths never cause allocation before data is available.
const maxDepth = limit.MaxDepth

func (in *input) value(depth int) (any, error) {
	if depth > maxDepth {
		return nil, errors.New("msgpack: nesting limit exceeded")
	}
	raw, err := in.take(1)
	if err != nil {
		return nil, err
	}
	code := raw[0]
	switch {
	case code < 0x80:
		return uint64(code), nil
	case code < 0x90:
		return in.mapping(uint64(code&15), depth)
	case code < 0xa0:
		return in.array(uint64(code&15), depth)
	case code < 0xc0:
		p, err := in.take(uint64(code & 31))
		return string(p), err
	case code >= 0xe0:
		return int64(int8(code)), nil
	}
	switch code {
	case 0xc0:
		return nil, nil
	case 0xc1:
		return nil, errors.New("msgpack: reserved format 0xc1")
	case 0xc2, 0xc3:
		return code == 0xc3, nil
	case 0xca:
		n, err := in.number(4)
		return math.Float32frombits(uint32(n)), err
	case 0xcb:
		n, err := in.number(8)
		return math.Float64frombits(n), err
	case 0xcc, 0xcd, 0xce, 0xcf:
		return in.number(1 << (code - 0xcc))
	case 0xd0, 0xd1, 0xd2, 0xd3:
		width := 1 << (code - 0xd0)
		n, err := in.number(width)
		shift := 64 - width*8
		return int64(n<<shift) >> shift, err
	case 0xd4, 0xd5, 0xd6, 0xd7, 0xd8:
		return in.ext(1 << (code - 0xd4))
	}
	var width int
	switch {
	case code <= 0xc6:
		width = 1 << (code - 0xc4)
	case code <= 0xc9:
		width = 1 << (code - 0xc7)
	case code <= 0xdb:
		width = 1 << (code - 0xd9)
	case code <= 0xdd:
		width = 2 << (code - 0xdc)
	default:
		width = 2 << (code - 0xde)
	}
	n, err := in.number(width)
	if err != nil {
		return nil, err
	}
	switch {
	case code <= 0xc6:
		p, err := in.take(n)
		return bytes.Clone(p), err
	case code <= 0xc9:
		return in.ext(n)
	case code <= 0xdb:
		p, err := in.take(n)
		return string(p), err
	case code <= 0xdd:
		return in.array(n, depth)
	default:
		return in.mapping(n, depth)
	}
}

func (in *input) array(n uint64, depth int) ([]any, error) {
	if n > uint64(len(*in)) {
		return nil, io.ErrUnexpectedEOF
	}
	items := make([]any, 0, min(n, 16))
	for range n {
		item, err := in.value(depth + 1)
		if err != nil {
			return nil, err
		}
		items = append(items, item)
	}
	return items, nil
}

func (in *input) mapping(n uint64, depth int) (pairs, error) {
	if n > uint64(len(*in))/2 {
		return nil, io.ErrUnexpectedEOF
	}
	items := make(pairs, 0, min(n, 16))
	for range n {
		key, err := in.value(depth + 1)
		if err != nil {
			return nil, err
		}
		value, err := in.value(depth + 1)
		if err != nil {
			return nil, err
		}
		items = append(items, pair{key, value})
	}
	return items, nil
}

func (in *input) ext(n uint64) (any, error) {
	typ, err := in.take(1)
	if err != nil {
		return nil, err
	}
	p, err := in.take(n)
	if err != nil {
		return nil, err
	}
	if typ[0] != 0xff {
		return extension{int8(typ[0]), bytes.Clone(p)}, nil
	}
	var sec int64
	var nano uint32
	switch n {
	case 4:
		sec = int64(binary.BigEndian.Uint32(p))
	case 8:
		bits := binary.BigEndian.Uint64(p)
		sec = int64(bits & ((1 << 34) - 1))
		nano = uint32(bits >> 34)
	case 12:
		nano = binary.BigEndian.Uint32(p)
		sec = int64(binary.BigEndian.Uint64(p[4:]))
	default:
		return nil, fmt.Errorf("msgpack: invalid timestamp length %d", n)
	}
	if nano >= 1e9 {
		return nil, errors.New("msgpack: invalid timestamp nanoseconds")
	}
	return time.Unix(sec, int64(nano)).UTC(), nil
}

type output []byte

func (out *output) number(code byte, width int, n uint64) {
	*out = append(*out, code)
	for i := width - 1; i >= 0; i-- {
		*out = append(*out, byte(n>>(8*i)))
	}
}

func (out *output) unsigned(n uint64) {
	switch {
	case n < 128:
		*out = append(*out, byte(n))
	case n <= math.MaxUint8:
		out.number(0xcc, 1, n)
	case n <= math.MaxUint16:
		out.number(0xcd, 2, n)
	case n <= math.MaxUint32:
		out.number(0xce, 4, n)
	default:
		out.number(0xcf, 8, n)
	}
}

func (out *output) signed(n int64) {
	switch {
	case n >= 0:
		out.unsigned(uint64(n))
	case n >= -32:
		*out = append(*out, byte(n))
	case n >= math.MinInt8:
		out.number(0xd0, 1, uint64(n))
	case n >= math.MinInt16:
		out.number(0xd1, 2, uint64(n))
	case n >= math.MinInt32:
		out.number(0xd2, 4, uint64(n))
	default:
		out.number(0xd3, 8, uint64(n))
	}
}

// header emits the shortest prefix for a length in the given format family.
// code16 names the 16-bit-length format even for families without an 8-bit form.
func (out *output) header(n int, fixed byte, fixedLimit int, code16 byte) error {
	switch {
	case n < fixedLimit:
		*out = append(*out, fixed|byte(n))
	case n <= math.MaxUint8 && code16 != 0xdc && code16 != 0xde:
		out.number(code16-1, 1, uint64(n))
	case n <= math.MaxUint16:
		out.number(code16, 2, uint64(n))
	case uint64(n) <= math.MaxUint32:
		out.number(code16+1, 4, uint64(n))
	default:
		return fmt.Errorf("msgpack: length %d exceeds uint32 range", n)
	}
	return nil
}

func (out *output) ext(typ int8, p []byte) error {
	switch n := len(p); n {
	case 1, 2, 4, 8, 16:
		codes := [...]byte{1: 0xd4, 2: 0xd5, 4: 0xd6, 8: 0xd7, 16: 0xd8}
		*out = append(*out, codes[n])
	default:
		if err := out.header(n, 0, 0, 0xc8); err != nil {
			return err
		}
	}
	*out = append(*out, byte(typ))
	*out = append(*out, p...)
	return nil
}

func (out *output) timestamp(tm time.Time) {
	sec, nano := tm.Unix(), uint64(tm.Nanosecond())
	switch {
	case sec >= 0 && sec <= math.MaxUint32 && nano == 0:
		*out = append(*out, 0xd6, 0xff)
		*out = binary.BigEndian.AppendUint32(*out, uint32(sec))
	case sec >= 0 && sec < 1<<34:
		*out = append(*out, 0xd7, 0xff)
		*out = binary.BigEndian.AppendUint64(*out, nano<<34|uint64(sec))
	default:
		*out = append(*out, 0xc7, 12, 0xff)
		*out = binary.BigEndian.AppendUint32(*out, uint32(nano))
		*out = binary.BigEndian.AppendUint64(*out, uint64(sec))
	}
}
