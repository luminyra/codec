package limit

import (
	"errors"
	"math"
)

// Budget bounds the cumulative size of typed destination allocations.
// A floor allows small encodings of wide records. The budget belongs to
// one decode, including all of its nested collections.
type Budget uint64

func Destination(input int) Budget {
	if uint64(input) > math.MaxUint64/64 {
		return math.MaxUint64
	}
	return Budget(max(1<<20, uint64(input)*64))
}

func (b *Budget) Charge(count int, size uintptr) error {
	if size != 0 && uint64(count) > uint64(*b)/uint64(size) {
		return errors.New("destination allocation limit exceeded")
	}
	*b -= Budget(uint64(count) * uint64(size))
	return nil
}
