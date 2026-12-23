package parquet

import (
	"encoding/binary"
	"errors"
)

// This file implements the Snappy block format, which Parquet uses for page
// compression: https://github.com/google/snappy/blob/main/format_description.txt

var errSnappy = errors.New("parquet: corrupt Snappy data")

// snappyDecode decompresses src, whose uncompressed length must equal size.
// A size that src cannot produce is rejected before allocating.
func snappyDecode(src []byte, size int) ([]byte, error) {
	if size < 0 || size > maxSnappyRatio*len(src) {
		return nil, errSnappy
	}
	n, k := binary.Uvarint(src)
	if k <= 0 || n != uint64(size) {
		return nil, errSnappy
	}
	dst := make([]byte, 0, size)
	var err error
	for i := k; i < len(src); {
		tag := src[i]
		switch tag & 3 {
		case 0:
			length := int(tag >> 2)
			i++
			if length >= 60 {
				extra := length - 59
				if i+extra > len(src) {
					return nil, errSnappy
				}
				length = 0
				for j := extra - 1; j >= 0; j-- {
					length = length<<8 | int(src[i+j])
				}
				i += extra
			}
			length++
			if length <= 0 || length > len(src)-i || length > size-len(dst) {
				return nil, errSnappy
			}
			dst = append(dst, src[i:i+length]...)
			i += length
			continue
		case 1:
			if i+2 > len(src) {
				return nil, errSnappy
			}
			length, offset := 4+int(tag>>2&7), int(tag&0xe0)<<3|int(src[i+1])
			i += 2
			if dst, err = snappyCopy(dst, offset, length, size); err != nil {
				return nil, err
			}
		case 2:
			if i+3 > len(src) {
				return nil, errSnappy
			}
			length, offset := 1+int(tag>>2), int(binary.LittleEndian.Uint16(src[i+1:]))
			i += 3
			if dst, err = snappyCopy(dst, offset, length, size); err != nil {
				return nil, err
			}
		case 3:
			if i+5 > len(src) {
				return nil, errSnappy
			}
			length, offset := 1+int(tag>>2), int(binary.LittleEndian.Uint32(src[i+1:]))
			i += 5
			if dst, err = snappyCopy(dst, offset, length, size); err != nil {
				return nil, err
			}
		}
	}
	if len(dst) != size {
		return nil, errSnappy
	}
	return dst, nil
}

// snappyCopy appends length bytes starting offset bytes back. The ranges may
// overlap, which repeats a short pattern. dst has room for size bytes.
func snappyCopy(dst []byte, offset, length, size int) ([]byte, error) {
	n := len(dst)
	if offset <= 0 || offset > n || length > size-n {
		return nil, errSnappy
	}
	dst = dst[:n+length]
	if length < 16 { // as most are; calling copy would take longer
		for i := n; i < len(dst); i++ {
			dst[i] = dst[i-offset]
		}
		return dst, nil
	}
	// Each round doubles the bytes there are to copy from.
	for from := n - offset; n < len(dst); {
		n += copy(dst[n:], dst[from:n])
	}
	return dst, nil
}

const (
	snappyBlock     = 1 << 16 // matches never cross blocks, so offsets fit two bytes
	snappyTableBits = 14
)

// snappyEncode compresses src with greedy hash matching of four-byte sequences.
func snappyEncode(src []byte) []byte {
	dst := binary.AppendUvarint(make([]byte, 0, len(src)+len(src)/6+16), uint64(len(src)))
	var table [1 << snappyTableBits]int32
	for start := 0; start < len(src); start += snappyBlock {
		block := src[start:min(start+snappyBlock, len(src))]
		clear(table[:])
		dst = snappyEncodeBlock(dst, block, &table)
	}
	return dst
}

func snappyHash(u uint32) uint32 { return u * 0x1e35a7bd >> (32 - snappyTableBits) }

func snappyEncodeBlock(dst, src []byte, table *[1 << snappyTableBits]int32) []byte {
	literal := 0 // start of the pending literal
	for i := 0; i+4 <= len(src); {
		u := binary.LittleEndian.Uint32(src[i:])
		h := snappyHash(u)
		candidate := int(table[h]) - 1 // stored positions are offset by one so zero means empty
		table[h] = int32(i + 1)
		if candidate < 0 || binary.LittleEndian.Uint32(src[candidate:]) != u {
			i++
			continue
		}
		dst = snappyLiteral(dst, src[literal:i])
		length := 4
		for i+length < len(src) && src[candidate+length] == src[i+length] {
			length++
		}
		dst = snappyCopyOp(dst, i-candidate, length)
		i += length
		literal = i
	}
	return snappyLiteral(dst, src[literal:])
}

func snappyLiteral(dst, lit []byte) []byte {
	if len(lit) == 0 {
		return dst
	}
	n := len(lit) - 1
	switch {
	case n < 60:
		dst = append(dst, byte(n)<<2)
	case n < 1<<8:
		dst = append(dst, 60<<2, byte(n))
	case n < 1<<16:
		dst = append(dst, 61<<2, byte(n), byte(n>>8))
	default:
		dst = append(dst, 62<<2, byte(n), byte(n>>8), byte(n>>16))
	}
	return append(dst, lit...)
}

// snappyCopyOp emits two-byte-offset copies of at most 64 bytes each.
func snappyCopyOp(dst []byte, offset, length int) []byte {
	for length > 0 {
		n := min(length, 64)
		dst = append(dst, byte(n-1)<<2|2, byte(offset), byte(offset>>8))
		length -= n
	}
	return dst
}
