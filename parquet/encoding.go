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

// decodePlain appends n PLAIN values of a physical type to v.
func decodePlain(v *values, data []byte, typ, typeLength, n int) error {
	need := func(size int) error {
		if size < 0 || n > len(data)/max(size, 1) {
			return errEncoding
		}
		return nil
	}
	switch typ {
	case typeBoolean:
		if n > len(data)*8 {
			return errEncoding
		}
		for i := range n {
			v.bools = append(v.bools, data[i/8]>>(i%8)&1 == 1)
		}
	case typeInt32:
		if err := need(4); err != nil {
			return err
		}
		for i := range n {
			v.ints = append(v.ints, int64(int32(binary.LittleEndian.Uint32(data[4*i:]))))
		}
	case typeInt64:
		if err := need(8); err != nil {
			return err
		}
		for i := range n {
			v.ints = append(v.ints, int64(binary.LittleEndian.Uint64(data[8*i:])))
		}
	case typeInt96:
		if err := need(12); err != nil {
			return err
		}
		for i := range n {
			v.ints = append(v.ints, int96Nanos(data[12*i:]))
		}
	case typeFloat:
		if err := need(4); err != nil {
			return err
		}
		for i := range n {
			v.floats = append(v.floats, float64(math.Float32frombits(binary.LittleEndian.Uint32(data[4*i:]))))
		}
	case typeDouble:
		if err := need(8); err != nil {
			return err
		}
		for i := range n {
			v.floats = append(v.floats, math.Float64frombits(binary.LittleEndian.Uint64(data[8*i:])))
		}
	case typeByteArray:
		for range n {
			if len(data) < 4 {
				return errEncoding
			}
			size := binary.LittleEndian.Uint32(data)
			if uint64(size) > uint64(len(data)-4) {
				return errEncoding
			}
			v.bytes = append(v.bytes, data[4:4+size:4+size])
			data = data[4+size:]
		}
	case typeFixed:
		if typeLength == 0 {
			for range n {
				v.bytes = append(v.bytes, []byte{})
			}
			return nil
		}
		if err := need(typeLength); err != nil {
			return err
		}
		for i := range n {
			v.bytes = append(v.bytes, data[i*typeLength:(i+1)*typeLength:(i+1)*typeLength])
		}
	default:
		return fmt.Errorf("%w: unknown physical type %d", errEncoding, typ)
	}
	return nil
}

// int96Nanos converts a legacy INT96 timestamp (nanoseconds of the day and a
// Julian day number) to Unix nanoseconds.
func int96Nanos(b []byte) int64 {
	nanos := int64(binary.LittleEndian.Uint64(b))
	day := int64(binary.LittleEndian.Uint32(b[8:]))
	const unixEpochJulianDay = 2440588
	return (day-unixEpochJulianDay)*86400e9 + nanos
}

// decodeHybrid reads n values of the RLE/bit-packing hybrid encoding.
func decodeHybrid(data []byte, width, n int) ([]int, error) {
	if width < 0 || width > 32 {
		return nil, errEncoding
	}
	out := make([]int, 0, min(n, 1<<16))
	for len(out) < n {
		header, k := binary.Uvarint(data)
		if k <= 0 {
			return nil, errEncoding
		}
		data = data[k:]
		if header&1 == 0 {
			count := header >> 1
			size := (width + 7) / 8
			if len(data) < size || count == 0 {
				return nil, errEncoding
			}
			var value int
			for i := size - 1; i >= 0; i-- {
				value = value<<8 | int(data[i])
			}
			data = data[size:]
			for range min(count, uint64(n-len(out))) {
				out = append(out, value)
			}
			continue
		}
		groups := header >> 1
		if groups == 0 || groups > uint64(len(data)) {
			return nil, errEncoding
		}
		size := int(groups) * width
		if size > len(data) {
			return nil, errEncoding
		}
		packed := unpack(data[:size], width, int(groups)*8)
		data = data[size:]
		out = append(out, packed[:min(len(packed), n-len(out))]...)
	}
	return out, nil
}

// unpack reads n little-endian bit-packed values of the given width.
func unpack(data []byte, width, n int) []int {
	out := make([]int, n)
	var acc uint64
	var have int
	mask := uint64(1)<<width - 1
	for i := range out {
		for have < width {
			acc |= uint64(data[0]) << have
			data = data[1:]
			have += 8
		}
		out[i] = int(acc & mask)
		acc >>= width
		have -= width
	}
	return out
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

// decodeDeltaBinary reads DELTA_BINARY_PACKED integers and returns them with
// the number of bytes consumed. Arithmetic wraps, as writers rely on it.
func decodeDeltaBinary(data []byte, limit int) ([]int64, int, error) {
	pos := 0
	next := func() (uint64, error) {
		u, k := binary.Uvarint(data[pos:])
		if k <= 0 {
			return 0, errEncoding
		}
		pos += k
		return u, nil
	}
	signed := func() (int64, error) {
		u, err := next()
		return int64(u>>1) ^ -int64(u&1), err
	}
	blockSize, err := next()
	if err != nil {
		return nil, 0, err
	}
	miniblocks, err := next()
	if err != nil {
		return nil, 0, err
	}
	total, err := next()
	if err != nil {
		return nil, 0, err
	}
	first, err := signed()
	if err != nil {
		return nil, 0, err
	}
	if blockSize == 0 || blockSize%128 != 0 || miniblocks == 0 || blockSize%miniblocks != 0 ||
		(blockSize/miniblocks)%32 != 0 || total > uint64(limit) {
		return nil, 0, errEncoding
	}
	perMini := int(blockSize / miniblocks)
	out := make([]int64, 0, total)
	if total == 0 {
		return out, pos, nil
	}
	out = append(out, first)
	prev := first
	for uint64(len(out)) < total {
		minDelta, err := signed()
		if err != nil {
			return nil, 0, err
		}
		if pos+int(miniblocks) > len(data) {
			return nil, 0, errEncoding
		}
		widths := data[pos : pos+int(miniblocks)]
		pos += int(miniblocks)
		for _, w := range widths {
			if uint64(len(out)) >= total {
				break
			}
			if w > 64 {
				return nil, 0, errEncoding
			}
			size := perMini * int(w) / 8
			if pos+size > len(data) {
				return nil, 0, errEncoding
			}
			for _, d := range unpack64(data[pos:pos+size], int(w), perMini) {
				if uint64(len(out)) >= total {
					break
				}
				prev = int64(uint64(prev) + uint64(minDelta) + d)
				out = append(out, prev)
			}
			pos += size
		}
	}
	return out, pos, nil
}

// unpack64 reads n bit-packed values of up to 64 bits.
func unpack64(data []byte, width, n int) []uint64 {
	out := make([]uint64, n)
	if width == 0 {
		return out
	}
	bit := 0
	for i := range out {
		var v uint64
		for got := 0; got < width; {
			b := data[bit/8] >> (bit % 8)
			take := min(8-bit%8, width-got)
			v |= uint64(b&(1<<take-1)) << got
			got += take
			bit += take
		}
		out[i] = v
	}
	return out
}

// decodeDeltaLength reads DELTA_LENGTH_BYTE_ARRAY values and returns the
// bytes consumed.
func decodeDeltaLength(data []byte, n int) ([][]byte, int, error) {
	lengths, pos, err := decodeDeltaBinary(data, n)
	if err != nil {
		return nil, 0, err
	}
	if len(lengths) != n {
		return nil, 0, errEncoding
	}
	out := make([][]byte, n)
	for i, l := range lengths {
		if l < 0 || l > int64(len(data)-pos) {
			return nil, 0, errEncoding
		}
		out[i] = data[pos : pos+int(l) : pos+int(l)]
		pos += int(l)
	}
	return out, pos, nil
}

// decodeDeltaByteArray reads DELTA_BYTE_ARRAY values: a shared prefix length
// and a suffix for each.
func decodeDeltaByteArray(data []byte, n int) ([][]byte, error) {
	prefixes, pos, err := decodeDeltaBinary(data, n)
	if err != nil {
		return nil, err
	}
	suffixes, _, err := decodeDeltaLength(data[pos:], n)
	if err != nil || len(prefixes) != n {
		return nil, errEncoding
	}
	out := make([][]byte, n)
	var prev []byte
	for i := range n {
		p := prefixes[i]
		if p < 0 || p > int64(len(prev)) {
			return nil, errEncoding
		}
		v := make([]byte, 0, int(p)+len(suffixes[i]))
		v = append(append(v, prev[:p]...), suffixes[i]...)
		out[i], prev = v, v
	}
	return out, nil
}

// decodeByteStreamSplit reassembles values whose bytes are stored in one
// stream per byte position.
func decodeByteStreamSplit(v *values, data []byte, typ, typeLength, n int) error {
	width := map[int]int{typeInt32: 4, typeFloat: 4, typeInt64: 8, typeDouble: 8, typeFixed: typeLength}[typ]
	if width == 0 || len(data) != width*n {
		return errEncoding
	}
	plain := make([]byte, len(data))
	for i := range n {
		for b := range width {
			plain[i*width+b] = data[b*n+i]
		}
	}
	return decodePlain(v, plain, typ, typeLength, n)
}
