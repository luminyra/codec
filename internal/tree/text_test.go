package tree

import (
	"errors"
	"math"
	"strconv"
	"testing"
)

func TestParseFloatRange(t *testing.T) {
	for _, tc := range []struct {
		literal string
		bits    int
		want    float64
		err     error
	}{
		{"0e9999", 64, 0, nil},
		{"-0x0p+9999", 32, math.Copysign(0, -1), nil},
		{"5e-324", 64, math.SmallestNonzeroFloat64, nil},
		{"0x1p-149", 32, math.SmallestNonzeroFloat32, nil},
		{"1e-9999", 64, 0, strconv.ErrRange},
		{"-0xEp-9999", 32, 0, strconv.ErrRange},
		{"1e9999", 64, 0, strconv.ErrRange},
		{"x", 32, 0, strconv.ErrSyntax},
	} {
		t.Run(tc.literal, func(t *testing.T) {
			got, err := ParseFloat(tc.literal, tc.bits)
			if !errors.Is(err, tc.err) || err == nil && math.Float64bits(got) != math.Float64bits(tc.want) {
				t.Errorf("ParseFloat = %g, %v; want %g, %v", got, err, tc.want, tc.err)
			}
		})
	}
}
