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

// chunk holds the decoded values of one column in the current row group.
type chunk struct {
	vals    values
	defined []bool // nil for a required column
	next    int    // next value in vals
}

// rowReader reads rows of a reflected type. Reader[T] and Codec share it.
type rowReader struct {
	r        io.ReaderAt
	rowType  reflect.Type
	bindings []binding
	groups   []tstruct
	group    int // next row group to load
	chunks   []chunk
	row      int // next row in the loaded group
	rows     int // rows in the loaded group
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
	rr := &rowReader{r: r, rowType: rowType}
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
	tr := thriftReader{data: buf}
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
		for i, b := range rr.bindings {
			if err := rr.assign(b, &rr.chunks[i], row.FieldByIndex(b.col.index)); err != nil {
				return n, err
			}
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
	rr.chunks = make([]chunk, len(rr.bindings))
	for i, b := range rr.bindings {
		if b.leaf == nil {
			rr.chunks[i] = chunk{defined: make([]bool, rows)}
			continue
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

// readChunk reads and decodes every page of a column chunk.
func (rr *rowReader) readChunk(meta tstruct, l *leaf, rows int) (chunk, error) {
	start := meta.i64(9)
	if meta.has(11) && meta.i64(11) > 0 && meta.i64(11) < start {
		start = meta.i64(11)
	}
	size := meta.i64(7)
	if start < 0 || size < 0 || size > maxPage*4 {
		return chunk{}, errThrift
	}
	data := make([]byte, size)
	if _, err := rr.r.ReadAt(data, start); err != nil {
		return chunk{}, &readError{err}
	}
	compression := int(meta.i32(4))
	var c chunk
	var dict *values
	if l.optional {
		c.defined = make([]bool, 0, rows)
	}
	read := 0
	tr := thriftReader{data: data}
	for read < rows {
		header, err := tr.readStruct()
		if err != nil {
			return chunk{}, err
		}
		compressed, raw := int(header.i32(3)), int(header.i32(2))
		if compressed < 0 || compressed > len(data)-tr.pos || raw < 0 || raw > maxPage {
			return chunk{}, errThrift
		}
		page := data[tr.pos : tr.pos+compressed]
		tr.pos += compressed
		switch header.i32(1) {
		case 2: // DICTIONARY_PAGE
			body, err := decompress(compression, page, raw)
			if err != nil {
				return chunk{}, err
			}
			dict = &values{}
			if err := decodePlain(dict, body, l.phys, l.length, int(header.sub(7).i32(1))); err != nil {
				return chunk{}, err
			}
		case 0: // DATA_PAGE
			h := header.sub(5)
			body, err := decompress(compression, page, raw)
			if err != nil {
				return chunk{}, err
			}
			n := int(h.i32(1))
			if n < 0 || n > rows-read {
				return chunk{}, errEncoding
			}
			if l.optional {
				if len(body) < 4 || int(binary.LittleEndian.Uint32(body)) > len(body)-4 {
					return chunk{}, errEncoding
				}
				size := int(binary.LittleEndian.Uint32(body))
				if body, err = c.levels(body[4:4+size], body[4+size:], n); err != nil {
					return chunk{}, err
				}
			}
			if err := c.decodeValues(body, int(h.i32(2)), l, dict, c.nonNull(n)); err != nil {
				return chunk{}, err
			}
			read += n
		case 3: // DATA_PAGE_V2
			h := header.sub(8)
			n, repLen, defLen := int(h.i32(1)), int(h.i32(6)), int(h.i32(5))
			if n < 0 || n > rows-read || repLen < 0 || defLen < 0 || repLen+defLen > len(page) {
				return chunk{}, errEncoding
			}
			levels := page[repLen : repLen+defLen]
			body := page[repLen+defLen:]
			if h.boolean(7, true) {
				if body, err = decompress(compression, body, raw-repLen-defLen); err != nil {
					return chunk{}, err
				}
			}
			if l.optional {
				if _, err := c.levels(levels, nil, n); err != nil {
					return chunk{}, err
				}
			}
			if err := c.decodeValues(body, int(h.i32(4)), l, dict, c.nonNull(n)); err != nil {
				return chunk{}, err
			}
			read += n
		}
	}
	if !l.optional && c.vals.len() != rows {
		return chunk{}, errEncoding
	}
	return c, nil
}

// levels appends the definition levels of n values and returns rest.
func (c *chunk) levels(encoded, rest []byte, n int) ([]byte, error) {
	levels, err := decodeHybrid(encoded, 1, n)
	if err != nil {
		return nil, err
	}
	for _, l := range levels {
		c.defined = append(c.defined, l == 1)
	}
	return rest, nil
}

// nonNull counts the defined values among the last n entries.
func (c *chunk) nonNull(n int) int {
	if c.defined == nil {
		return n
	}
	count := 0
	for _, d := range c.defined[len(c.defined)-n:] {
		if d {
			count++
		}
	}
	return count
}

func (c *chunk) decodeValues(data []byte, encoding int, l *leaf, dict *values, n int) error {
	switch encoding {
	case encPlain:
		return decodePlain(&c.vals, data, l.phys, l.length, n)
	case encPlainDictionary, encRLEDictionary:
		if dict == nil {
			return fmt.Errorf("%w: dictionary page missing", errEncoding)
		}
		if n == 0 {
			return nil
		}
		if len(data) == 0 {
			return errEncoding
		}
		indexes, err := decodeHybrid(data[1:], int(data[0]), n)
		if err != nil {
			return err
		}
		for _, i := range indexes {
			if err := c.vals.appendIndex(dict, i); err != nil {
				return err
			}
		}
		return nil
	case encRLE:
		if l.phys != typeBoolean || len(data) < 4 {
			return errEncoding
		}
		bits, err := decodeHybrid(data[4:], 1, n)
		for _, b := range bits {
			c.vals.bools = append(c.vals.bools, b == 1)
		}
		return err
	case encDeltaBinary:
		ints, _, err := decodeDeltaBinary(data, n)
		if err == nil && len(ints) != n {
			err = errEncoding
		}
		if l.phys == typeInt32 {
			for i := range ints {
				ints[i] = int64(int32(ints[i]))
			}
		}
		c.vals.ints = append(c.vals.ints, ints...)
		return err
	case encDeltaLength:
		b, _, err := decodeDeltaLength(data, n)
		c.vals.bytes = append(c.vals.bytes, b...)
		return err
	case encDeltaByteArray:
		b, err := decodeDeltaByteArray(data, n)
		c.vals.bytes = append(c.vals.bytes, b...)
		return err
	case encByteStreamSplit:
		return decodeByteStreamSplit(&c.vals, data, l.phys, l.length, n)
	}
	return fmt.Errorf("parquet: unsupported encoding %d", encoding)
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
	if c.defined != nil && !c.defined[rr.row] {
		if !b.col.optional {
			return fmt.Errorf("parquet: column %q has a null in row %d; use a pointer field", b.col.name, rr.row)
		}
		dst.SetZero()
		return nil
	}
	k := c.next
	c.next++
	if b.col.optional {
		dst.Set(reflect.New(b.col.elem))
		dst = dst.Elem()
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
		dst.SetString(string(v.bytes[k]))
	case dst.Kind() == reflect.Slice:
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
