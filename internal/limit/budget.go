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

// ErrExceeded reports a decode that would allocate more than its Budget.
// Its message already carries the prefix that codec.Decode adds, so Decode
// returns it, and errors wrapping it, as they are.
var ErrExceeded = errors.New("codec: decode: destination allocation limit exceeded")

func (b *Budget) Charge(count int, size uintptr) error {
	if size != 0 && uint64(count) > uint64(*b)/uint64(size) {
		return ErrExceeded
	}
	*b -= Budget(uint64(count) * uint64(size))
	return nil
}
