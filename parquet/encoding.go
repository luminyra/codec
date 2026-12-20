package parquet

import (
	"encoding/binary"
	"errors"
	"fmt"
	"math"
)

var errEncoding = errors.New("parquet: corrupt page data")

// Physical types.
const (
	typeBoolean   = 0
	typeInt32     = 1
	typeInt64     = 2
	typeInt96     = 3
	typeFloat     = 4
	typeDouble    = 5
	typeByteArray = 6
	typeFixed     = 7
)

// Encodings.
const (
	encPlain           = 0
	encPlainDictionary = 2
	encRLE             = 3
	encBitPacked       = 4
	encDeltaBinary     = 5
	encDeltaLength     = 6
	encDeltaByteArray  = 7
	encRLEDictionary   = 8
	encByteStreamSplit = 9
)

// values holds the non-null values of one column chunk. Only the slice for
// the column's physical type is used. INT96 timestamps are stored as Unix
// nanoseconds in ints.
type values struct {
	bools  []bool
	ints   []int64
	floats []float64
	bytes  [][]byte
}

func (v *values) len() int {
	return len(v.bools) + len(v.ints) + len(v.floats) + len(v.bytes)
}

// reset empties v, keeping its capacity but no references to pages.
func (v *values) reset() {
	clear(v.bytes)
	v.bools, v.ints, v.floats, v.bytes = v.bools[:0], v.ints[:0], v.floats[:0], v.bytes[:0]
}

// appendIndex appends dictionary entry i to v.
func (v *values) appendIndex(dict *values, i int) error {
	switch {
	case i < 0:
	case dict.ints != nil && i < len(dict.ints):
		v.ints = append(v.ints, dict.ints[i])
		return nil
	case dict.floats != nil && i < len(dict.floats):
		v.floats = append(v.floats, dict.floats[i])
		return nil
	case dict.bytes != nil && i < len(dict.bytes):
		v.bytes = append(v.bytes, dict.bytes[i])
		return nil
	case dict.bools != nil && i < len(dict.bools):
		v.bools = append(v.bools, dict.bools[i])
		return nil
	}
	return fmt.Errorf("%w: dictionary index %d out of range", errEncoding, i)
}

// decodePlain appends n PLAIN values of a physical type to v and returns the
// bytes they occupy. Booleans occupy whole bytes, so a caller decoding a page
// in parts passes a multiple of 8 for every part but the last.
func decodePlain(v *values, data []byte, typ, typeLength, n int) (int, error) {
	need := func(size int) error {
		if size < 0 || n > len(data)/max(size, 1) {
			return errEncoding
		}
		return nil
	}
	switch typ {
	case typeBoolean:
		if n > len(data)*8 {
			return 0, errEncoding
		}
		for i := range n {
			v.bools = append(v.bools, data[i/8]>>(i%8)&1 == 1)
		}
		return (n + 7) / 8, nil
	case typeInt32:
		if err := need(4); err != nil {
			return 0, err
		}
		for i := range n {
			v.ints = append(v.ints, int64(int32(binary.LittleEndian.Uint32(data[4*i:]))))
		}
		return 4 * n, nil
	case typeInt64:
		if err := need(8); err != nil {
			return 0, err
		}
		for i := range n {
			v.ints = append(v.ints, int64(binary.LittleEndian.Uint64(data[8*i:])))
		}
		return 8 * n, nil
	case typeInt96:
		if err := need(12); err != nil {
			return 0, err
		}
		for i := range n {
			v.ints = append(v.ints, int96Nanos(data[12*i:]))
		}
		return 12 * n, nil
	case typeFloat:
		if err := need(4); err != nil {
			return 0, err
		}
		for i := range n {
			v.floats = append(v.floats, float64(math.Float32frombits(binary.LittleEndian.Uint32(data[4*i:]))))
		}
		return 4 * n, nil
	case typeDouble:
		if err := need(8); err != nil {
			return 0, err
		}
		for i := range n {
			v.floats = append(v.floats, math.Float64frombits(binary.LittleEndian.Uint64(data[8*i:])))
		}
		return 8 * n, nil
	case typeByteArray:
		used := 0
		for range n {
			rest := data[used:]
			if len(rest) < 4 {
				return 0, errEncoding
			}
			size := binary.LittleEndian.Uint32(rest)
			if uint64(size) > uint64(len(rest)-4) {
				return 0, errEncoding
			}
			v.bytes = append(v.bytes, rest[4:4+size:4+size])
			used += 4 + int(size)
		}
		return used, nil
	case typeFixed:
		if typeLength == 0 {
			for range n {
				v.bytes = append(v.bytes, []byte{})
			}
			return 0, nil
		}
		if err := need(typeLength); err != nil {
			return 0, err
		}
		for i := range n {
			v.bytes = append(v.bytes, data[i*typeLength:(i+1)*typeLength:(i+1)*typeLength])
		}
		return n * typeLength, nil
	}
	return 0, fmt.Errorf("%w: unknown physical type %d", errEncoding, typ)
}

// int96Nanos converts a legacy INT96 timestamp (nanoseconds of the day and a
// Julian day number) to Unix nanoseconds.
func int96Nanos(b []byte) int64 {
	nanos := int64(binary.LittleEndian.Uint64(b))
	day := int64(binary.LittleEndian.Uint32(b[8:]))
	const unixEpochJulianDay = 2440588
	return (day-unixEpochJulianDay)*86400e9 + nanos
}

// hybrid reads the RLE/bit-packing hybrid encoding one value at a time. A run
// is expanded only as it is read, so a header of a few bytes that repeats a
// value millions of times costs no memory, and a bit-packed run is read in
// place rather than unpacked into a slice 64 times its size.
type hybrid struct {
	data   []byte
	width  int
	left   int    // values not yet read
	run    uint64 // repeats of value left in the current run
	value  int
	packed []byte // the current bit-packed run
	bit    int    // offset in packed of its next value, in bits
	unread int    // values of the bit-packed run not yet read
}

// nextPacked returns the next value of the bit-packed run.
func (h *hybrid) nextPacked() int {
	var acc uint64
	first := h.bit / 8
	shift := uint(h.bit % 8)
	for i, b := range h.packed[first:min(len(h.packed), (h.bit+h.width+7)/8)] {
		acc |= uint64(b) << (8 * i)
	}
	h.bit += h.width
	h.unread--
	return int(acc >> shift & (uint64(1)<<h.width - 1))
}

func newHybrid(data []byte, width, n int) (*hybrid, error) {
	if width < 0 || width > 32 {
		return nil, errEncoding
	}
	return &hybrid{data: data, width: width, left: n}, nil
}

// load reads the next run header.
func (h *hybrid) load() error {
	header, k := binary.Uvarint(h.data)
	if k <= 0 {
		return errEncoding
	}
	h.data = h.data[k:]
	if header&1 == 0 {
		count := header >> 1
		size := (h.width + 7) / 8
		if len(h.data) < size || count == 0 {
			return errEncoding
		}
		h.value = 0
		for i := size - 1; i >= 0; i-- {
			h.value = h.value<<8 | int(h.data[i])
		}
		h.data, h.run = h.data[size:], count
		return nil
	}
	groups := header >> 1
	if groups == 0 || groups > uint64(len(h.data)) {
		return errEncoding
	}
	if h.width == 0 {
		h.value, h.run = 0, groups*8 // zero-width values are all zero
		return nil
	}
	size := int(groups) * h.width
	if size > len(h.data) {
		return errEncoding
	}
	h.packed, h.bit, h.unread = h.data[:size], 0, int(groups)*8
	h.data = h.data[size:]
	return nil
}

// next returns the next value.
func (h *hybrid) next() (int, error) {
	if h.left <= 0 {
		return 0, errEncoding
	}
	for h.run == 0 && h.unread == 0 {
		if err := h.load(); err != nil {
			return 0, err
		}
	}
	h.left--
	if h.run > 0 {
		h.run--
		return h.value, nil
	}
	return h.nextPacked(), nil
}

// count returns how many of the values not yet read equal v, reading runs
// as a whole. It consumes h.
func (h *hybrid) count(v int) (int, error) {
	n := 0
	for h.left > 0 {
		for h.run == 0 && h.unread == 0 {
			if err := h.load(); err != nil {
				return 0, err
			}
		}
		if h.run > 0 {
			take := int(min(h.run, uint64(h.left)))
			if h.value == v {
				n += take
			}
			h.run, h.left = 0, h.left-take
			continue
		}
		take := min(h.unread, h.left)
		for range take {
			if h.nextPacked() == v {
				n++
			}
		}
		h.unread, h.left = 0, h.left-take
	}
	return n, nil
}

// encodeRuns writes levels as RLE runs of the hybrid encoding.
func encodeRuns(dst []byte, levels []uint8, width int) []byte {
	for i := 0; i < len(levels); {
		j := i
		for j < len(levels) && levels[j] == levels[i] {
			j++
		}
		dst = binary.AppendUvarint(dst, uint64(j-i)<<1)
		for b := 0; b < (width+7)/8; b++ {
			dst = append(dst, levels[i]>>(8*b))
		}
		i = j
	}
	return dst
}

// maxDeltaBlock bounds the values in one DELTA_BINARY_PACKED block. Writers
// use 128; the bound keeps a header from demanding a huge miniblock.
const maxDeltaBlock = 1 << 12

// delta reads DELTA_BINARY_PACKED integers one at a time, unpacking one
// miniblock at a time. Arithmetic wraps, as writers rely on it.
type delta struct {
	data       []byte
	pos        int
	total      int // values the header declares
	left       int // values not yet read
	miniblocks int
	perMini    int
	prev       int64
	minDelta   int64
	widths     []byte   // bit widths of the miniblocks of the block not yet unpacked
	mini       []uint64 // unread deltas of the current miniblock
}

func (d *delta) uvarint() (uint64, error) {
	u, k := binary.Uvarint(d.data[d.pos:])
	if k <= 0 {
		return 0, errEncoding
	}
	d.pos += k
	return u, nil
}

func (d *delta) varint() (int64, error) {
	u, err := d.uvarint()
	return int64(u>>1) ^ -int64(u&1), err
}

// newDelta reads the header of a DELTA_BINARY_PACKED page that declares at
// most limit values.
func newDelta(data []byte, limit int) (*delta, error) {
	d := &delta{data: data}
	var header [3]uint64
	for i := range header {
		u, err := d.uvarint()
		if err != nil {
			return nil, err
		}
		header[i] = u
	}
	first, err := d.varint()
	if err != nil {
		return nil, err
	}
	blockSize, miniblocks, total := header[0], header[1], header[2]
	if blockSize == 0 || blockSize > maxDeltaBlock || blockSize%128 != 0 || miniblocks == 0 || miniblocks > blockSize ||
		blockSize%miniblocks != 0 || (blockSize/miniblocks)%32 != 0 || limit < 0 || total > uint64(limit) {
		return nil, errEncoding
	}
	d.total, d.left = int(total), int(total)
	d.miniblocks, d.perMini = int(miniblocks), int(blockSize/miniblocks)
	d.prev = first
	return d, nil
}

// next returns the next integer.
func (d *delta) next() (int64, error) {
	if d.left <= 0 {
		return 0, errEncoding
	}
	if d.left == d.total {
		d.left--
		return d.prev, nil
	}
	for len(d.mini) == 0 {
		if len(d.widths) == 0 {
			minDelta, err := d.varint()
			if err != nil {
				return 0, err
			}
			if d.pos+d.miniblocks > len(d.data) {
				return 0, errEncoding
			}
			d.minDelta, d.widths = minDelta, d.data[d.pos:d.pos+d.miniblocks]
			d.pos += d.miniblocks
		}
		w := int(d.widths[0])
		d.widths = d.widths[1:]
		if w > 64 {
			return 0, errEncoding
		}
		size := d.perMini * w / 8
		if d.pos+size > len(d.data) {
			return 0, errEncoding
		}
		// Only the values still needed are unpacked; the last miniblock is
		// padded to full size.
		d.mini = unpack64(d.mini[:0], d.data[d.pos:d.pos+size], w, min(d.perMini, d.left))
		d.pos += size
	}
	d.prev = int64(uint64(d.prev) + uint64(d.minDelta) + d.mini[0])
	d.mini = d.mini[1:]
	d.left--
	return d.prev, nil
}

// end returns the position after the last value without consuming d.
func (d delta) end() (int, error) {
	d.mini = nil // keep d's buffer unshared
	for d.left > 0 {
		if _, err := d.next(); err != nil {
			return 0, err
		}
	}
	return d.pos, nil
}

// unpack64 appends n bit-packed values of up to 64 bits to out.
func unpack64(out []uint64, data []byte, width, n int) []uint64 {
	bit := 0
	for range n {
		var v uint64
		for got := 0; got < width; {
			b := data[bit/8] >> (bit % 8)
			take := min(8-bit%8, width-got)
			v |= uint64(b&(1<<take-1)) << got
			got += take
			bit += take
		}
		out = append(out, v)
	}
	return out
}

// deltaLength reads DELTA_LENGTH_BYTE_ARRAY values: the delta-encoded
// lengths of all values, then their bytes.
type deltaLength struct {
	lengths *delta
	data    []byte // bytes of the values not yet read
}

func newDeltaLength(data []byte, n int) (*deltaLength, error) {
	lengths, err := newDelta(data, n)
	if err != nil {
		return nil, err
	}
	if lengths.total != n {
		return nil, errEncoding
	}
	pos, err := lengths.end()
	if err != nil {
		return nil, err
	}
	return &deltaLength{lengths: lengths, data: data[pos:]}, nil
}

func (d *deltaLength) next() ([]byte, error) {
	l, err := d.lengths.next()
	if err != nil {
		return nil, err
	}
	if l < 0 || l > int64(len(d.data)) {
		return nil, errEncoding
	}
	v := d.data[:l:l]
	d.data = d.data[l:]
	return v, nil
}

// deltaByteArray reads DELTA_BYTE_ARRAY values: the length of the prefix each
// shares with the previous value, then the suffixes as DELTA_LENGTH_BYTE_ARRAY.
type deltaByteArray struct {
	prefixes *delta
	suffixes *deltaLength
	last     []byte
}

func newDeltaByteArray(data []byte, n int) (*deltaByteArray, error) {
	prefixes, err := newDelta(data, n)
	if err != nil {
		return nil, err
	}
	if prefixes.total != n {
		return nil, errEncoding
	}
	pos, err := prefixes.end()
	if err != nil {
		return nil, err
	}
	suffixes, err := newDeltaLength(data[pos:], n)
	if err != nil {
		return nil, err
	}
	return &deltaByteArray{prefixes: prefixes, suffixes: suffixes}, nil
}

// next returns the next value. A value without a suffix shares the bytes of
// the previous one, since readers copy values out of a page.
func (d *deltaByteArray) next() ([]byte, error) {
	p, err := d.prefixes.next()
	if err != nil {
		return nil, err
	}
	s, err := d.suffixes.next()
	if err != nil {
		return nil, err
	}
	if p < 0 || p > int64(len(d.last)) {
		return nil, errEncoding
	}
	if len(s) == 0 {
		d.last = d.last[:p:p]
	} else {
		d.last = append(append(make([]byte, 0, int(p)+len(s)), d.last[:p]...), s...)
	}
	return d.last, nil
}

// byteStreamSplit reassembles values whose bytes are stored in one stream per
// byte position.
type byteStreamSplit struct {
	data       []byte
	typ        int
	typeLength int
	width      int
	n          int // values in the page
	i          int // next value
}

func newByteStreamSplit(data []byte, typ, typeLength, n int) (*byteStreamSplit, error) {
	width := 0
	switch typ {
	case typeInt32, typeFloat:
		width = 4
	case typeInt64, typeDouble:
		width = 8
	case typeFixed:
		width = typeLength
	}
	if width <= 0 || n > len(data)/width || len(data) != width*n {
		return nil, errEncoding
	}
	return &byteStreamSplit{data: data, typ: typ, typeLength: typeLength, width: width, n: n}, nil
}

func (b *byteStreamSplit) fill(v *values, n int) (int, error) {
	n = min(n, b.n-b.i)
	plain := make([]byte, 0, n*b.width)
	for j := b.i; j < b.i+n; j++ {
		for k := range b.width {
			plain = append(plain, b.data[k*b.n+j])
		}
	}
	b.i += n
	_, err := decodePlain(v, plain, b.typ, b.typeLength, n)
	return n, err
}
