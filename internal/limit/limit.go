// Package limit holds the bounds that every format applies to untrusted input.
package limit

// MaxDepth bounds the nesting of arrays, maps, records and tables that a
// format decodes or encodes. Recursion past it would let a few kilobytes of
// input, or a cyclic Go value, exhaust the goroutine stack, which ends the
// process instead of returning an error.
const MaxDepth = 512
