package parquet

import (
	"encoding/binary"
	"math/rand/v2"
	"testing"
)

// BenchmarkSnappyDecode decompresses 1 MiB: rows of a table, whose matches
// are short to medium, one value repeated, and text of random letters, which
// has few matches.
func BenchmarkSnappyDecode(b *testing.B) {
	const size = 1 << 20
	rng := rand.New(rand.NewPCG(1, 2))
	var rows, letters []byte
	for i := 0; len(rows) < size; i++ {
		rows = binary.LittleEndian.AppendUint64(rows, uint64(i%997))
		rows = append(rows, "customer-"...)
		rows = binary.LittleEndian.AppendUint32(rows, rng.Uint32N(5000))
	}
	for len(letters) < size {
		letters = append(letters, byte('a'+rng.IntN(26)))
	}
	for _, bc := range []struct {
		name string
		data []byte
	}{{"rows", rows}, {"constant", make([]byte, size)}, {"letters", letters}} {
		b.Run(bc.name, func(b *testing.B) {
			compressed := snappyEncode(bc.data)
			b.SetBytes(int64(len(bc.data)))
			b.ReportAllocs()
			for b.Loop() {
				if _, err := snappyDecode(compressed, len(bc.data)); err != nil {
					b.Fatal(err)
				}
			}
		})
	}
}
