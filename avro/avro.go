// Package avro encodes Avro data with known writer and reader schemas.
// A codec may use raw binary or a Confluent frame with a fixed schema ID.
//
// Records map to structs, whose avro tags name the fields, or to maps with
// string keys. A union with null maps to a pointer or interface. Logical types
// map to time.Time (date and timestamps), time.Duration (time of day) and
// big.Rat (decimal). Decoding into an interface yields map[string]any for
// records and maps, []any for arrays, int for int and int64 for long.
// Encoding picks a union branch by the value's Go type; a [Union] names the
// branch explicitly and, as a decoding target, reports the branch read.
//
// An array whose items occupy no bytes, such as an array of null, holds up
// to Config.MaxCollection items in both directions. Records, arrays and maps
// nest up to 512 levels when decoding and encoding, which also stops a cyclic
// Go value with an error. Decoding errors match [codec.ErrMalformed], and a
// Go type that the schema cannot hold matches [codec.ErrUnsupportedType].
package avro

import (
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"math"
	"reflect"
	"slices"
	"strings"

	"github.com/luminyra/codec"
	"github.com/luminyra/codec/internal/format"
	"github.com/luminyra/codec/internal/limit"
)

// Config specifies the writer schema, optional reader schema, and wire format.
type Config struct {
	// Schema is the required JSON writer schema for both encoding and decoding.
	Schema string
	// ReaderSchema is the JSON schema to resolve against the writer for decoding.
	// An empty string uses Schema directly.
	ReaderSchema string
	// SchemaID is the writer ID in the five-byte Confluent header. Zero uses raw binary.
	SchemaID int
	// MaxCollection bounds the items of an array whose items occupy no
	// bytes, which input could otherwise repeat without end. Encoding a
	// longer array returns an error as well. Zero uses 10,000.
	MaxCollection int
	// BudgetMultiplier scales the allocation bounds of a decode. Zero
	// selects 64. Unmarshal first reads the input into generic values and
	// then stores them in the destination; each step may allocate an
	// estimated multiplier times the input size, with a 1 MiB minimum.
	BudgetMultiplier uint64
}

type avroCodec struct {
	writer           *schema
	reader           *schema
	id               uint32
	maxCollection    int
	budgetMultiplier uint64
}

// New parses the schemas, validates their compatibility, and returns a codec
// safe for concurrent use. Each codec reads one writer version and rejects
// frames carrying a different schema ID. Reading follows the schema
// resolution rules of the Avro specification, including type promotion,
// field defaults and aliases.
func New(cfg Config) (codec.Codec, error) {
	if cfg.SchemaID < 0 || uint64(cfg.SchemaID) > math.MaxUint32 {
		return nil, fmt.Errorf("avro: schema ID %d is outside the uint32 range", cfg.SchemaID)
	}
	if cfg.MaxCollection < 0 {
		return nil, errors.New("avro: MaxCollection must be non-negative")
	}
	if cfg.MaxCollection == 0 {
		cfg.MaxCollection = defaultMaxCollection
	}
	// Each schema is parsed on its own. Names in a different version of the
	// same record never affect reference resolution in this one.
	writer, err := parse(cfg.Schema)
	if err != nil {
		return nil, fmt.Errorf("avro: writer schema: %w", err)
	}
	reader := writer
	if cfg.ReaderSchema != "" {
		if reader, err = parse(cfg.ReaderSchema); err != nil {
			return nil, fmt.Errorf("avro: reader schema: %w", err)
		}
		if err := compatible(writer, reader, &checked{results: map[[2]*schema]error{}}); err != nil {
			return nil, fmt.Errorf("avro: incompatible reader schema: %w", err)
		}
	}
	return &avroCodec{writer, reader, uint32(cfg.SchemaID), cfg.MaxCollection, cfg.BudgetMultiplier}, nil
}

func (c *avroCodec) ContentType() string { return "application/avro" }

func (c *avroCodec) Marshal(v any) ([]byte, error) {
	e := encoder{maxCollection: c.maxCollection}
	if c.id != 0 {
		e.buf = binary.BigEndian.AppendUint32([]byte{0}, c.id)
	}
	if err := e.encode(c.writer, reflect.ValueOf(v), 0); err != nil {
		return nil, err
	}
	return e.buf, nil
}

func (c *avroCodec) Unmarshal(data []byte, v any) error {
	dst := reflect.ValueOf(v)
	if dst.Kind() != reflect.Pointer || dst.IsNil() {
		return fmt.Errorf("avro: decoding requires a non-nil pointer, got %T: %w", v, codec.ErrUnsupportedType)
	}
	return format.Malformed(c.unmarshal(data, dst))
}

func (c *avroCodec) unmarshal(data []byte, dst reflect.Value) error {
	if c.id != 0 {
		if len(data) < 5 {
			return fmt.Errorf("avro: Confluent header: %w", io.ErrUnexpectedEOF)
		}
		if data[0] != 0 {
			return fmt.Errorf("avro: invalid Confluent magic byte %#x", data[0])
		}
		if id := binary.BigEndian.Uint32(data[1:5]); id != c.id {
			return fmt.Errorf("avro: received writer schema ID %d, expected %d", id, c.id)
		}
		data = data[5:]
	}
	budget := limit.Destination(len(data), c.budgetMultiplier)
	d := decoder{data: data, maxCollection: c.maxCollection, tree: budget}
	generic, err := d.read(c.writer, c.reader, 0)
	if err != nil {
		return err
	}
	if d.remaining() != 0 {
		return errors.New("avro: trailing data")
	}
	a := assigner{budget}
	return a.assign(c.reader, generic, dst.Elem(), 0)
}

// fieldError locates a failure inside nested records. Each record on the way
// out appends its field instead of wrapping the error again, so a deep failure
// costs one segment per level and the message is rendered only when read.
type fieldError struct {
	err    error
	path   []string // innermost field first
	offset int      // input position of a decoding failure, or -1
}

func inField(err error, record, field string, offset int) error {
	fe, ok := err.(*fieldError)
	if !ok {
		fe = &fieldError{err: err, offset: offset}
	}
	fe.path = append(fe.path, record+"."+field)
	return fe
}

func (e *fieldError) Error() string {
	var b strings.Builder
	b.WriteString(e.err.Error())
	b.WriteString(" (field ")
	for i, segment := range slices.Backward(e.path) {
		b.WriteString(segment)
		if i > 0 {
			b.WriteString(" > ")
		}
	}
	if e.offset >= 0 {
		fmt.Fprintf(&b, " at byte %d", e.offset)
	}
	b.WriteByte(')')
	return b.String()
}

func (e *fieldError) Unwrap() error { return e.err }
