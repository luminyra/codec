package limit

import (
	"errors"
	"math"
)

// Budget bounds the cumulative size of typed destination allocations.
// A floor allows small encodings of wide records. The budget belongs to
// one decode, including all of its nested collections.
type Budget uint64

func Destination(input int, multiplier uint64) Budget {
	if multiplier == 0 {
		multiplier = 64
	}
	if uint64(input) > math.MaxUint64/multiplier {
		return math.MaxUint64
	}
	return Budget(max(1<<20, uint64(input)*multiplier))
}

func (b *Budget) Charge(count int, size uintptr) error {
	if size != 0 && uint64(count) > uint64(*b)/uint64(size) {
		return errors.New("codec: decode: destination allocation limit exceeded")
	}
	*b -= Budget(uint64(count) * uint64(size))
	return nil
}
