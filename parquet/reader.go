package parquet

import (
	"bytes"
	"compress/gzip"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"math"
	"reflect"
	"time"
)

// maxPage bounds the uncompressed size a page header may claim.
const maxPage = 1 << 30

// A compressed page cannot expand beyond the limit of its format, so a page
// header that claims more than its compressed bytes can produce is rejected
// before the output is allocated. A Snappy copy element produces at most 64
// bytes from 3 input bytes. Deflate produces at most 258 bytes from a match
// coded in 2 bits, which is its well-known 1032:1 limit; the Gzip header and
// trailer only lower the ratio.
const (
	maxSnappyRatio  = 22
	maxDeflateRatio = 1032
)

// leaf is a top-level primitive column of a file.
type leaf struct {
	name     string
	ordinal  int // position among all leaf columns, which orders column chunks
	phys     int
	length   int
	optional bool
	repeated bool
	group    bool
	unit     timeUnit
	date     bool
	unsigned bool
}

// binding connects a struct field to a file column. A nil leaf is a missing
// optional column, which always reads as nil.
type binding struct {
	col  *column
	leaf *leaf
}

// window bounds the values a column decodes ahead of the rows that use them,
// and windowBytes the bytes of variable-length values it builds ahead.
const (
	window      = 1 << 10
	windowBytes = 1 << 20
)

// chunk reads the entries of one column in the current row group. It holds
// the column chunk's bytes, decompresses one page at a time and decodes at
// most a window of values ahead, so its memory follows the bytes of the file
// however many values a page repeats.
type chunk struct {
	leaf        *leaf
	tr          thriftReader // pages of the column chunk
	compression int
	dict        *values
	left        int // entries in pages not yet started

	levels  *hybrid // definition levels of the current page; nil for a required column
	entries int     // entries left in the current page
	pending int     // values of the current page not yet decoded
	page    pageValues
	vals    values // decoded values not yet assigned
	next    int    // next value in vals
}

// rowReader reads rows of a reflected type. Reader[T] and Codec share it.
type rowReader struct {
	r        io.ReaderAt
	size     int64 // file size, which bounds every column chunk
	rowType  reflect.Type
	bindings []binding
	groups   []tstruct
	group    int   // next row group to load
	loaded   int64 // bytes of the column chunks read so far
	chunks   []*chunk
	row      int // next row in the loaded group
	rows     int // rows in the loaded group
	// limit bounds the bytes that read fills, counted in used: each row,
	// each value a pointer field allocates and each string or byte slice.
	// Zero means no limit.
	limit, used int64
}

func newRowReader(r io.ReaderAt, size int64, rowType reflect.Type) (*rowReader, error) {
	cols, err := columnsOf(rowType)
	if err != nil {
		return nil, err
	}
	if r == nil || size < 0 {
		return nil, errors.New("parquet: reader must be non-nil and file size non-negative")
	}
	meta, err := readFooter(r, size)
	if err != nil {
		return nil, err
	}
	leaves, err := topLevel(meta.list(2))
	if err != nil {
		return nil, err
	}
	rr := &rowReader{r: r, size: size, rowType: rowType}
	for i := range cols {
		c := &cols[i]
		l, ok := leaves[c.name]
		switch {
		case !ok && c.optional:
			rr.bindings = append(rr.bindings, binding{col: c})
			continue
		case !ok:
			return nil, fmt.Errorf("parquet: file has no column %q; use a pointer field for a column that may be absent", c.name)
		case l.group || l.repeated:
			return nil, fmt.Errorf("parquet: column %q is nested or repeated, which is not supported", c.name)
		}
		if err := compatible(c, l); err != nil {
			return nil, err
		}
		rr.bindings = append(rr.bindings, binding{c, l})
	}
	for _, g := range meta.list(4) {
		group, ok := g.(tstruct)
		if !ok {
			return nil, errThrift
		}
		rr.groups = append(rr.groups, group)
	}
	return rr, nil
}

// rowBytes returns the bytes one row occupies in a slice, with the struct a
// pointer row points to.
func (rr *rowReader) rowBytes() int64 {
	n := rr.rowType.Size()
	if rr.rowType.Kind() == reflect.Pointer {
		n += rr.rowType.Elem().Size()
	}
	return int64(max(n, 1))
}

// declared returns the rows that the row groups not yet loaded declare.
func (rr *rowReader) declared() int64 {
	var n int64
	for _, g := range rr.groups[rr.group:] {
		n += min(max(g.i64(3), 0), math.MaxInt32)
	}
	return n
}

func (rr *rowReader) tooLarge() error {
	return fmt.Errorf("%w: rows exceed the %d-byte limit of the codec; raise CodecConfig.MaxBytes or read the file with a Reader", errLimit, rr.limit)
}

// readError is a failure of the io.ReaderAt, which says nothing about the file.
type readError struct{ err error }

func (e *readError) Error() string { return "parquet: read file: " + e.err.Error() }
func (e *readError) Unwrap() error { return e.err }

func readFooter(r io.ReaderAt, size int64) (tstruct, error) {
	if size < 12 {
		return nil, errors.New("parquet: file is too small")
	}
	var tail [8]byte
	if _, err := r.ReadAt(tail[:], size-8); err != nil {
		return nil, &readError{err}
	}
	var head [4]byte
	if _, err := r.ReadAt(head[:], 0); err != nil {
		return nil, &readError{err}
	}
	if !bytes.Equal(tail[4:], magic) || !bytes.Equal(head[:], magic) {
		return nil, errors.New("parquet: not a Parquet file (missing PAR1 magic)")
	}
	n := int64(binary.LittleEndian.Uint32(tail[:4]))
	if n > size-12 {
		return nil, errors.New("parquet: footer length exceeds the file")
	}
	buf := make([]byte, n)
	if _, err := r.ReadAt(buf, size-8-n); err != nil {
		return nil, &readError{err}
	}
	tr := newThriftReader(buf)
	return tr.readStruct()
}

// topLevel walks the flattened schema tree, numbering leaves in order and
// returning the direct children of the root by name.
func topLevel(elements []any) (map[string]*leaf, error) {
	if len(elements) == 0 {
		return nil, errThrift
	}
	out := map[string]*leaf{}
	pos, leaves := 1, 0
	var walk func(depth int) (*leaf, error)
	walk = func(depth int) (*leaf, error) {
		if pos >= len(elements) || depth > maxThriftDepth {
			return nil, errThrift
		}
		e, ok := elements[pos].(tstruct)
		if !ok {
			return nil, errThrift
		}
		pos++
		l := &leaf{name: e.str(4), optional: e.i32(3) == 1, repeated: e.i32(3) == 2}
		if children := int(e.i32(5)); children > 0 || !e.has(1) {
			l.group = true
			for range children {
				if _, err := walk(depth + 1); err != nil {
					return nil, err
				}
			}
			return l, nil
		}
		l.ordinal, l.phys, l.length = leaves, int(e.i32(1)), int(e.i32(2))
		leaves++
		logical := e.sub(10)
		switch {
		case logical.has(logicalDate) || e.i32(6) == convDate && e.has(6):
			l.date = true
		case logical.has(logicalTimestamp):
			switch unit := logical.sub(logicalTimestamp).sub(2); {
			case unit.has(1):
				l.unit = unitMillis
			case unit.has(2):
				l.unit = unitMicros
			case unit.has(3):
				l.unit = unitNanos
			}
		case e.has(6) && e.i32(6) == convTimestampMillis:
			l.unit = unitMillis
		case e.has(6) && e.i32(6) == convTimestampMicros:
			l.unit = unitMicros
		case l.phys == typeInt96:
			l.unit = unitNanos
		}
		converted := e.i32(6)
		l.unsigned = (logical.has(logicalInteger) && !logical.sub(logicalInteger).boolean(2, true)) ||
			(e.has(6) && converted >= convUint8 && converted <= convUint64)
		return l, nil
	}
	root, ok := elements[0].(tstruct)
	if !ok {
		return nil, errThrift
	}
	for range int(root.i32(5)) {
		l, err := walk(1)
		if err != nil {
			return nil, err
		}
		if _, dup := out[l.name]; dup {
			return nil, fmt.Errorf("parquet: file has more than one column named %q", l.name)
		}
		out[l.name] = l
	}
	return out, nil
}

// compatible checks that column l can fill field c.
func compatible(c *column, l *leaf) error {
	ok := false
	switch k := c.elem.Kind(); {
	case c.elem == timeType:
		ok = (l.phys == typeInt64 && l.unit != unitNone) || (l.phys == typeInt32 && l.date) || l.phys == typeInt96
	case k == reflect.Bool:
		ok = l.phys == typeBoolean
	case c.elem.ConvertibleTo(reflect.TypeFor[int64]()) && k != reflect.Float32 && k != reflect.Float64 && k != reflect.String:
		ok = l.phys == typeInt32 || l.phys == typeInt64
	case k == reflect.Float32:
		ok = l.phys == typeFloat
	case k == reflect.Float64:
		ok = l.phys == typeFloat || l.phys == typeDouble
	case k == reflect.String, k == reflect.Slice:
		ok = l.phys == typeByteArray || l.phys == typeFixed
	case k == reflect.Array:
		ok = l.phys == typeFixed && l.length == c.length
	}
	if !ok {
		return fmt.Errorf("parquet: column %q (physical type %d) cannot fill a %v field", c.name, l.phys, c.elem)
	}
	return nil
}

// read fills up to rows.Len() rows and returns the count. It returns io.EOF
// after the last row.
func (rr *rowReader) read(rows reflect.Value) (int, error) {
	n := 0
	for n < rows.Len() {
		if rr.row == rr.rows {
			if rr.group == len(rr.groups) {
				return n, io.EOF
			}
			if err := rr.load(); err != nil {
				return n, err
			}
			continue
		}
		row := rows.Index(n)
		if rr.rowType.Kind() == reflect.Pointer {
			row.Set(reflect.New(rr.rowType.Elem()))
			row = row.Elem()
		} else {
			row.SetZero()
		}
		rr.used += rr.rowBytes()
		for i, b := range rr.bindings {
			if err := rr.assign(b, rr.chunks[i], row.FieldByIndex(b.col.index)); err != nil {
				return n, err
			}
		}
		if rr.limit > 0 && rr.used > rr.limit {
			return n, rr.tooLarge()
		}
		rr.row++
		n++
	}
	if rr.row == rr.rows && rr.group == len(rr.groups) {
		return n, io.EOF
	}
	return n, nil
}

func (rr *rowReader) load() error {
	g := rr.groups[rr.group]
	rr.group++
	rows := g.i64(3)
	if rows < 0 || rows > math.MaxInt32 {
		return errThrift
	}
	columns := g.list(1)
	rr.chunks = make([]*chunk, len(rr.bindings))
	for i, b := range rr.bindings {
		if b.leaf == nil {
			continue // a missing column reads as nil without storing anything
		}
		if b.leaf.ordinal >= len(columns) {
			return errThrift
		}
		cc, _ := columns[b.leaf.ordinal].(tstruct)
		c, err := rr.readChunk(cc.sub(3), b.leaf, int(rows))
		if err != nil {
			return fmt.Errorf("parquet: column %q: %w", b.leaf.name, err)
		}
		rr.chunks[i] = c
	}
	rr.row, rr.rows = 0, int(rows)
	return nil
}

// readChunk reads the bytes of a column chunk of rows entries.
func (rr *rowReader) readChunk(meta tstruct, l *leaf, rows int) (*chunk, error) {
	start := meta.i64(9)
	if meta.has(11) && meta.i64(11) > 0 && meta.i64(11) < start {
		start = meta.i64(11)
	}
	size := meta.i64(7)
	if start < 0 || size < 0 || size > maxPage*4 {
		return nil, errThrift
	}
	if start > rr.size || size > rr.size-start {
		return nil, fmt.Errorf("%w: column chunk exceeds the file", errThrift)
	}
	// Chunks lie side by side. Row groups that share them would have a small
	// file decompressed as often as it has row groups.
	if rr.loaded += size; rr.loaded > rr.size {
		return nil, fmt.Errorf("%w: column chunks overlap", errThrift)
	}
	data := make([]byte, size)
	if _, err := rr.r.ReadAt(data, start); err != nil {
		return nil, &readError{err}
	}
	return &chunk{leaf: l, tr: newThriftReader(data), compression: int(meta.i32(4)), left: rows}, nil
}

// entry advances to the next entry and reports whether it holds a value.
func (c *chunk) entry() (bool, error) {
	for c.entries == 0 {
		if err := c.nextPage(); err != nil {
			return false, err
		}
	}
	c.entries--
	if c.levels == nil {
		return true, nil
	}
	level, err := c.levels.next()
	return level == 1, err
}

// value returns the index in c.vals of the value of the current entry.
func (c *chunk) value() (int, error) {
	if c.next == c.vals.len() {
		if c.pending == 0 {
			return 0, errEncoding
		}
		c.vals.reset()
		n, err := c.page.fill(&c.vals, min(window, c.pending))
		if err != nil {
			return 0, err
		}
		c.pending -= n
		c.next = 0
	}
	c.next++
	return c.next - 1, nil
}

// nextPage reads page headers up to the next data page, loading a dictionary
// page on the way.
func (c *chunk) nextPage() error {
	for {
		header, err := c.tr.readStruct()
		if err != nil {
			return err
		}
		compressed, raw := int(header.i32(3)), int(header.i32(2))
		if compressed < 0 || compressed > len(c.tr.data)-c.tr.pos || raw < 0 || raw > maxPage {
			return errThrift
		}
		page := c.tr.data[c.tr.pos : c.tr.pos+compressed]
		c.tr.pos += compressed
		switch header.i32(1) {
		case 2: // DICTIONARY_PAGE
			body, err := decompress(c.compression, page, raw)
			if err != nil {
				return err
			}
			// Entries of a zero-length type are all equal and occupy no
			// bytes, so a dictionary holds at most one.
			n := int(header.sub(7).i32(1))
			if c.leaf.phys == typeFixed && c.leaf.length == 0 && n > 1 {
				return fmt.Errorf("%w: dictionary of %d zero-length values", errEncoding, n)
			}
			c.dict = &values{}
			if _, err := decodePlain(c.dict, body, c.leaf.phys, c.leaf.length, n); err != nil {
				return err
			}
		case 0: // DATA_PAGE
			h := header.sub(5)
			body, err := decompress(c.compression, page, raw)
			if err != nil {
				return err
			}
			var levels []byte
			if c.leaf.optional {
				if len(body) < 4 || int(binary.LittleEndian.Uint32(body)) > len(body)-4 {
					return errEncoding
				}
				size := int(binary.LittleEndian.Uint32(body))
				levels, body = body[4:4+size], body[4+size:]
			}
			return c.start(levels, body, int(h.i32(2)), int(h.i32(1)))
		case 3: // DATA_PAGE_V2
			h := header.sub(8)
			n, repLen, defLen := int(h.i32(1)), int(h.i32(6)), int(h.i32(5))
			if repLen < 0 || defLen < 0 || repLen+defLen > len(page) || repLen+defLen > raw {
				return errEncoding
			}
			levels := page[repLen : repLen+defLen]
			body := page[repLen+defLen:]
			if h.boolean(7, true) {
				if body, err = decompress(c.compression, body, raw-repLen-defLen); err != nil {
					return err
				}
			}
			return c.start(levels, body, int(h.i32(4)), n)
		}
	}
}

// start begins a data page of n entries. The definition levels are counted
// run by run to learn how many values the page holds.
func (c *chunk) start(levels, body []byte, encoding, n int) error {
	if n < 0 || n > c.left {
		return errEncoding
	}
	c.left -= n
	values, defined := n, (*hybrid)(nil)
	if c.leaf.optional {
		defined, _ = newHybrid(levels, 1, n)
		counter := *defined
		var err error
		if values, err = counter.count(1); err != nil {
			return err
		}
	}
	page, err := newPageValues(body, encoding, c.leaf, c.dict, values)
	if err != nil {
		return err
	}
	c.levels, c.entries, c.pending, c.page = defined, n, values, page
	c.vals.reset()
	c.next = 0
	return nil
}

// pageValues decodes the values of one data page in order.
type pageValues interface {
	// fill appends between 1 and n values to v; n is positive.
	fill(v *values, n int) (int, error)
}

// newPageValues returns a decoder for the n values of a page in an encoding,
// which must be able to hold the column's physical type.
func newPageValues(data []byte, encoding int, l *leaf, dict *values, n int) (pageValues, error) {
	switch encoding {
	case encPlain:
		return &plainValues{data, l.phys, l.length}, nil
	case encPlainDictionary, encRLEDictionary:
		if dict == nil {
			return nil, fmt.Errorf("%w: dictionary page missing", errEncoding)
		}
		if n > 0 && len(data) == 0 {
			return nil, errEncoding
		}
		var indexes *hybrid
		if n > 0 {
			var err error
			if indexes, err = newHybrid(data[1:], int(data[0]), n); err != nil {
				return nil, err
			}
		}
		return &dictValues{indexes, dict}, nil
	case encRLE:
		if l.phys != typeBoolean || len(data) < 4 {
			return nil, errEncoding
		}
		bits, _ := newHybrid(data[4:], 1, n)
		return &boolValues{bits}, nil
	case encDeltaBinary:
		if l.phys != typeInt32 && l.phys != typeInt64 {
			return nil, encodingMismatch(encoding, l)
		}
		ints, err := newDelta(data, n)
		if err != nil {
			return nil, err
		}
		if ints.total != n {
			return nil, errEncoding
		}
		return &intValues{ints, l.phys == typeInt32}, nil
	case encDeltaLength:
		if l.phys != typeByteArray {
			return nil, encodingMismatch(encoding, l)
		}
		d, err := newDeltaLength(data, n)
		if err != nil {
			return nil, err
		}
		return &byteValues{d.next, -1}, nil
	case encDeltaByteArray:
		if l.phys != typeByteArray && l.phys != typeFixed {
			return nil, encodingMismatch(encoding, l)
		}
		d, err := newDeltaByteArray(data, n)
		if err != nil {
			return nil, err
		}
		length := -1
		if l.phys == typeFixed {
			length = l.length
		}
		return &byteValues{d.next, length}, nil
	case encByteStreamSplit:
		split, err := newByteStreamSplit(data, l.phys, l.length, n)
		if err != nil {
			return nil, err
		}
		return split, nil
	}
	return nil, fmt.Errorf("parquet: unsupported encoding %d", encoding)
}

type plainValues struct {
	data       []byte
	typ        int
	typeLength int
}

// fill decodes n values; the window keeps n a multiple of 8 for booleans
// until the last part of a page.
func (p *plainValues) fill(v *values, n int) (int, error) {
	used, err := decodePlain(v, p.data, p.typ, p.typeLength, n)
	p.data = p.data[used:]
	return n, err
}

type dictValues struct {
	indexes *hybrid
	dict    *values
}

func (d *dictValues) fill(v *values, n int) (int, error) {
	for range n {
		i, err := d.indexes.next()
		if err != nil {
			return 0, err
		}
		if err := v.appendIndex(d.dict, i); err != nil {
			return 0, err
		}
	}
	return n, nil
}

type boolValues struct{ bits *hybrid }

func (b *boolValues) fill(v *values, n int) (int, error) {
	for range n {
		bit, err := b.bits.next()
		if err != nil {
			return 0, err
		}
		v.bools = append(v.bools, bit == 1)
	}
	return n, nil
}

type intValues struct {
	ints  *delta
	int32 bool
}

func (d *intValues) fill(v *values, n int) (int, error) {
	for range n {
		x, err := d.ints.next()
		if err != nil {
			return 0, err
		}
		if d.int32 {
			x = int64(int32(x))
		}
		v.ints = append(v.ints, x)
	}
	return n, nil
}

// byteValues collects variable-length values. It stops early once it holds
// windowBytes, since each DELTA_BYTE_ARRAY value may repeat most of the page.
type byteValues struct {
	next   func() ([]byte, error)
	length int // required length of FIXED_LEN_BYTE_ARRAY values, or -1
}

func (b *byteValues) fill(v *values, n int) (int, error) {
	size := 0
	for i := range n {
		if size >= windowBytes {
			return i, nil
		}
		value, err := b.next()
		if err != nil {
			return 0, err
		}
		if b.length >= 0 && len(value) != b.length {
			return 0, fmt.Errorf("%w: value of %d bytes in a column of length %d", errEncoding, len(value), b.length)
		}
		v.bytes = append(v.bytes, value)
		size += len(value)
	}
	return n, nil
}

// errLimit reports rows beyond the byte limit of a codec.
var errLimit = errors.New("parquet: file too large")

func encodingMismatch(encoding int, l *leaf) error {
	return fmt.Errorf("%w: encoding %d cannot hold physical type %d", errEncoding, encoding, l.phys)
}

func decompress(codec int, data []byte, size int) ([]byte, error) {
	switch codec {
	case 0:
		if len(data) != size {
			return nil, errEncoding
		}
		return data, nil
	case 1:
		return snappyDecode(data, size)
	case 2:
		if size < 0 || size > maxDeflateRatio*len(data) {
			return nil, fmt.Errorf("%w: %d compressed bytes cannot hold %d", errEncoding, len(data), size)
		}
		z, err := gzip.NewReader(bytes.NewReader(data))
		if err != nil {
			return nil, err
		}
		out := make([]byte, size)
		if _, err := io.ReadFull(z, out); err != nil {
			return nil, err
		}
		if n, _ := z.Read(make([]byte, 1)); n != 0 {
			return nil, errEncoding
		}
		return out, nil
	}
	name := map[int]string{3: "LZO", 4: "Brotli", 5: "LZ4", 6: "Zstandard", 7: "LZ4 raw"}[codec]
	if name == "" {
		name = fmt.Sprint(codec)
	}
	return nil, fmt.Errorf("parquet: %s compression is not supported; write the file with Snappy, Gzip or no compression", name)
}

// assign stores the next entry of column chunk c in dst.
func (rr *rowReader) assign(b binding, c *chunk, dst reflect.Value) error {
	defined := false
	if b.leaf != nil {
		var err error
		if defined, err = c.entry(); err != nil {
			return fmt.Errorf("parquet: column %q: %w", b.leaf.name, err)
		}
	}
	if !defined {
		if !b.col.optional {
			return fmt.Errorf("parquet: column %q has a null in row %d; use a pointer field", b.col.name, rr.row)
		}
		dst.SetZero()
		return nil
	}
	k, err := c.value()
	if err != nil {
		return fmt.Errorf("parquet: column %q: %w", b.leaf.name, err)
	}
	if b.col.optional {
		dst.Set(reflect.New(b.col.elem))
		dst = dst.Elem()
		rr.used += int64(b.col.elem.Size())
	}
	v, l := &c.vals, b.leaf
	switch {
	case b.col.elem == timeType:
		n := v.ints[k]
		var t time.Time
		switch {
		case l.date:
			t = time.Unix(n*86400, 0)
		case l.unit == unitMillis:
			t = time.UnixMilli(n)
		case l.unit == unitMicros:
			t = time.UnixMicro(n)
		default:
			t = time.Unix(0, n)
		}
		dst.Set(reflect.ValueOf(t.UTC()))
	case dst.Kind() == reflect.Bool:
		dst.SetBool(v.bools[k])
	case dst.CanInt() || dst.CanUint():
		return setInteger(b.col.name, l, v.ints[k], dst)
	case dst.CanFloat():
		dst.SetFloat(v.floats[k])
	case dst.Kind() == reflect.String:
		rr.used += int64(len(v.bytes[k]))
		dst.SetString(string(v.bytes[k]))
	case dst.Kind() == reflect.Slice:
		rr.used += int64(len(v.bytes[k]))
		dst.SetBytes(append([]byte{}, v.bytes[k]...))
	case dst.Kind() == reflect.Array:
		reflect.Copy(dst, reflect.ValueOf(v.bytes[k]))
	}
	return nil
}

// setInteger stores a stored integer in an integer field, interpreting the
// bits of unsigned columns as unsigned and rejecting values out of range.
func setInteger(name string, l *leaf, n int64, dst reflect.Value) error {
	if l.unsigned && l.phys == typeInt32 {
		n = int64(uint32(n))
	}
	switch {
	case l.unsigned && n < 0: // an unsigned 64-bit value above MaxInt64
		if dst.CanUint() {
			dst.SetUint(uint64(n))
			return nil
		}
	case dst.CanInt() && !dst.OverflowInt(n):
		dst.SetInt(n)
		return nil
	case dst.CanUint() && n >= 0 && !dst.OverflowUint(uint64(n)):
		dst.SetUint(uint64(n))
		return nil
	}
	if l.unsigned {
		return fmt.Errorf("parquet: column %q value %d overflows %v", name, uint64(n), dst.Type())
	}
	return fmt.Errorf("parquet: column %q value %d overflows %v", name, n, dst.Type())
}
