<img align="right" src="https://images.luminyra.dev/luminyra/github/codec/logo-v5.webp" alt="A hand roller pressing a pattern into a paper strip." width="96" height="96">

# codec

Encode and decode configuration files and application data in Go 1.27 and later. The root module, including MessagePack, Avro, Parquet and CSV, depends on the standard library and the Luminyra coll and errs packages. Each format implements `codec.Codec` with a media type, marshal and unmarshal methods.

| Import | Format |
| --- | --- |
| `github.com/luminyra/codec/json` | Compact JSON via `encoding/json/v2`, with duration strings and strict unknown-field checks on read |
| `github.com/luminyra/codec/toml` | TOML 1.0 configuration files, including dotted keys, arrays of tables, and date/time values |
| `github.com/luminyra/codec/yaml` | Single-document YAML files |
| `github.com/luminyra/codec/msgpack` | MessagePack data with binary values and timestamp extensions |
| `github.com/luminyra/codec/proto` | Protobuf messages in binary or JSON form |
| `github.com/luminyra/codec/avro` | Avro records with explicit schemas and optional Confluent wire framing |
| `github.com/luminyra/codec/parquet` | Parquet row slices and streaming columnar reports |
| `github.com/luminyra/codec/csv` | CSV and TSV row slices and streaming tabular reports, with UTF-8 BOM and formula protection |

MessagePack, Avro, TOML, YAML and CSV limit cumulative typed slice elements, array values, map keys and values, and new pointer targets to 64 times the input size, with a 1 MiB minimum, and return an error matching `codec.ErrMalformed` beyond it. Avro also bounds the generic values it reads before storing them, by an estimate of their heap size, with a separate budget of the same size, so a dense array of small records can need a larger multiplier. Use `msgpack.UnmarshalWithBudget`, `avro.Config.BudgetMultiplier` or `csv.CodecConfig.MaxBytes` to change the bound (zero selects the default); TOML and YAML always use 64. `codec.Decode` prefixes failures with “codec: decode:” and preserves the error chain. The limit counts Go type sizes and excludes runtime overhead and custom unmarshaler allocations. Avro rejects `time-micros` values outside the range of `time.Duration`.

Protobuf is a separate Go module because it builds on `google.golang.org/protobuf`. Every other format ships in the root module.

<p align="center">
  <img src="https://images.luminyra.dev/luminyra/github/codec/cover.webp" alt="A colored-pencil drawing of a hand-cranked printing press feeding a sheet of paper between brass rollers." width="640">
</p>

Use `codec.NewRegistry(json.Lenient, msgpack.Codec)` to select a decoder from a Content-Type header. The first codec is the default. Lookup ignores case and media type parameters. Register one JSON variant per registry because both use `application/json`. Strict `json.Codec` catches unknown configuration fields. `json.Lenient` accepts additional fields when an event producer updates its schema.

`codec.Decode[T](c, data)` decodes into a new `T` and returns it. For a pointer type such as `*Order` it allocates the order first. `codec.New(contentType, marshal, unmarshal)` adapts a pair of functions to `codec.Codec`, for a format this module does not provide.

## Read and write a configuration

```go
import (
	"time"

	"github.com/luminyra/codec/toml"
)

type Config struct {
	Timeout time.Duration `toml:"timeout"`
	Workers int           `toml:"workers"`
}

func load(data []byte) (Config, error) {
	cfg := Config{Workers: 4}
	err := toml.Unmarshal(data, &cfg)
	return cfg, err
}

func save(cfg Config) ([]byte, error) {
	return toml.Marshal(cfg)
}
```

A file containing only `timeout = "30s"` sets the timeout and preserves the four-worker default. A typo such as `workres` returns an error. Use the decoded configuration after checking the error.

For layered configuration with `github.com/luminyra/conf`, pass the same function to `conf.File("app.toml", toml.Unmarshal)`. The file decoder reads its own format's field tags.

<p align="center">
  <a href="https://images.luminyra.dev/luminyra/github/codec/demo.webp"><img src="https://images.luminyra.dev/luminyra/github/codec/demo.webp" alt="JSON, TOML and YAML each store the timeout as the string 30s. Unmarshal reads it into a Go time.Duration and Marshal writes it back to the chosen format." width="760"></a>
</p>

## Messages and reports

- `msgpack.Codec` reads and writes tagged structs, byte slices, binary extensions and timestamp extensions. Unknown struct fields are skipped on read.
- `proto.Codec` preserves unknown binary fields. `proto.JSON` discards unknown JSON fields and uses the distinct media type `application/x-protobuf+json`. Pass a Protobuf message pointer to either codec.

### Avro

`avro.New` takes the writer schema in `Config.Schema`. Set `ReaderSchema` when a reader expects different fields or defaults. A nonzero `SchemaID` adds a Confluent header and checks the ID on read. The package supports all Avro primitives, records, enums, arrays, maps, unions and fixed values, including recursive named types.

Use a struct with `avro` tags or a string-keyed map for a record. A pointer can represent a union with null. Dates and timestamps map to `time.Time`, times of day to `time.Duration`, decimals to `big.Rat` and string-backed UUIDs to `string`. An array whose items occupy no bytes, such as an array of `null`, holds up to `Config.MaxCollection` items in both directions, 10,000 by default, counted across blocks. Records, arrays and maps nest up to 512 levels in both directions, so recursive schemas and cyclic values fail with an error. A union encodes a value in the branch of its own Go type first, such as `double` for a `float64` or the record named like a struct, and otherwise in the first branch that holds it without loss. To choose the branch yourself, pass `avro.Union{Type: "long", Value: v}`, where `Type` is the branch's full or short name or its Avro type name. The order of precedence is an explicit `Union`, then the value's own type, then a lossless branch. Decoding into an `avro.Union` reports the branch that was read in `Type`.

### Parquet

`parquet.Codec` writes a slice of flat structs as a complete file and reads into a pointer to a row slice. Pointer fields represent nullable columns. A `time.Time` field stores a UTC timestamp in microseconds by default. Add `timestamp(millisecond)`, `timestamp(nanosecond)` or `date` to its `parquet` tag to change the representation.

For large exports, create a writer with `parquet.NewWriter[T]`, which returns an error for an unsupported row type or configuration, pass successive slices to `Write`, then call `Close` to flush the last row group and file footer. The default row group holds 131,072 rows. `WriterConfig.Compression` defaults to `parquet.Snappy` and also accepts `parquet.Gzip` and `parquet.Uncompressed`.

`parquet.NewReader[T]` takes an `io.ReaderAt` and the file size. It reads selected columns by name from version 1 and 2 data pages, including dictionary, RLE, delta and byte-stream-split encodings and legacy INT96 timestamps. Requesting a nested or repeated column, or reading a column compressed with Zstandard, returns an error. Malformed files return an error: column chunks must lie within the file size, a compressed page cannot claim more output than Snappy or Gzip can produce from its bytes, two top-level columns cannot share a name, and the file metadata cannot decode to more than 64 times its size. Pages hold at most 1 GiB, and writers return an error for a larger page, so every file this package writes reads back. A reader decompresses one page of each column at a time and expands repeated values only as rows use them, so its memory follows the file and the batch passed to `Read`, even when a few bytes declare billions of rows. `Reader.All` returns an iterator over the remaining rows for a `range` loop. It yields an error once and then stops, and closes the reader when the loop ends or breaks.

`parquet.Codec.Unmarshal` materializes the whole file, so it fills at most the larger of 1 GiB and 64 times the file size, counting rows and the bytes of string and `[]byte` fields. Use `parquet.NewCodec(parquet.CodecConfig{MaxBytes: n})` to change that bound, or read large files with `parquet.NewReader`. `Codec.Marshal` accepts a slice or a pointer to one. A `timestamp(nanosecond)` field accepts times from 1677 to 2262 and returns an error for others, including the zero `time.Time`.

#### Untrusted Parquet input

The default `parquet.Codec` lets each `Unmarshal` call fill up to 1 GiB, which suits files your own services write. **For payloads from other senders, such as messages consumed with `github.com/luminyra/dove`, register a codec with a lower `MaxBytes`.** A good starting point is about 16 times the transport's message size limit: for example 16 MiB for the NATS default `max_payload` of 1 MiB. Every concurrent handler can hold that much, so multiply by the consumer's concurrency to get the worst case. Files over the bound fail with an error matching `codec.ErrMalformed`, which dove treats as a permanent failure. So do files whose row groups share column chunks, which no writer produces and which would have a small file decompressed again for every row group.

```go
reports, err := parquet.NewCodec(parquet.CodecConfig{MaxBytes: 16 << 20})
if err != nil {
	return err
}
payloads, err := codec.NewRegistry(json.Lenient, reports)
```

### CSV

`csv.Codec` (`text/csv`), along with `csv.Marshal` and `csv.Unmarshal`, encodes a slice of structs (or a pointer to one) as CSV and decodes into a pointer to a slice, matching columns by header name. Exported fields define columns in declaration order, `csv` tags set header names and options (`-` to omit, `omitempty` to map zero values to and from empty cells, and `date` to format `time.Time` as `YYYY-MM-DD`), and untagged embedded structs promote their fields unless they implement `encoding.TextMarshaler` or `encoding.TextUnmarshaler`. Pointer fields represent optional values (`nil` writes an empty cell and an empty cell reads as `nil`). Supported field types include primitives, `string`, `[]byte` (as UTF-8 text), `time.Time` (RFC 3339 by default), `time.Duration` (duration strings), and types implementing `encoding.TextMarshaler` or `encoding.TextUnmarshaler`.

For large exports and imports, `csv.NewWriter[T]` and `csv.NewReader[T]` stream rows in batches with bounded memory, and `Reader.All` returns an `iter.Seq2[T, error]` iterator that closes the reader when the loop finishes or breaks. Configure delimiters (such as `'\t'` for TSV), CRLF line endings, headerless positional mode, comments, and `StrictHeaders` (rejecting unknown CSV columns and missing non-pointer struct fields) via `WriterConfig`, `ReaderConfig`, and `csv.NewCodec`.

Writers protect against spreadsheet formula injection by default (`EscapeFormulas`), prefixing text cells beginning with `=`, `+`, `-`, `@`, `\t`, or `\r` with a single quote while preserving typed numeric fields, `time.Duration` values, and plain negative decimal numbers such as `"-12.34"`. Set `WriterConfig.Formulas` to `csv.AllowFormulas` for lossless machine-to-machine round-trips, or `csv.RejectFormulas` to refuse formula cells. Set `WriterConfig.WriteBOM` to emit a UTF-8 BOM for spreadsheet tools such as Microsoft Excel; readers strip a leading UTF-8 BOM automatically and reject invalid UTF-8 and duplicate header names.

Decoding errors return `*csv.RowError` carrying the 1-based data row, source line number, and column name, and matching `codec.ErrMalformed`. Readers bound each record to `ReaderConfig.MaxRowBytes` (16 MiB by default) and optional `ReaderConfig.MaxRows`, and `Codec.Unmarshal` bounds cumulative allocations to `CodecConfig.MaxBytes` (defaulting to the larger of 1 MiB and 64 times the input size).

## Encoding behavior

- The three configuration packages encode a `time.Duration` as a string such as `"30s"`. Pass a pointer to the original Go type to recover typed values when reading.
- MessagePack, Avro, TOML and YAML limit nesting to 512 levels when decoding and encoding and return an error beyond it, so hostile input cannot exhaust the stack.
- Every format returns an error matching `codec.ErrUnsupportedType` for a Go type it cannot hold, such as a channel, and for an `Unmarshal` target that is not a non-nil pointer. Other decoding errors match `codec.ErrMalformed`: invalid or truncated input, a value that does not fit its field, or input beyond a decoding limit. Both carry machine-readable codes for `errs.Code`: `CODEC_UNSUPPORTED_TYPE` and `CODEC_MALFORMED`. Only a failure of the `io.ReaderAt` behind a Parquet reader or the `io.Reader` behind a CSV reader matches neither.
- MessagePack stores an integer in a float field when the field represents it exactly, since JavaScript encoders write whole numbers as integers. JSON `null` sets a `time.Duration` to zero.
- TOML, YAML, Avro and MessagePack sort map keys, so equal values encode to equal bytes. TOML and YAML use the same field names and tags in both directions. Use `-` to skip a field or `,omitempty` to omit an empty field. When multiple fields map to the same key, the shallowest field takes precedence. A tie at that depth returns a marshal error.
- TOML and YAML write `[]byte` as UTF-8 text. A value implementing `encoding.TextMarshaler` can provide its own text, and `encoding.TextUnmarshaler` reads it back. TOML writes a `time.Time` as an offset date-time.
- TOML and YAML decoding errors name the line and the key and never quote the value, since a password without its quotes can end up in one. Keys are named, those of a map too. The error of a type's own `UnmarshalText` method is passed on as it is.
- TOML requires a table at the root and has no null value. Marshal leaves out keys whose value is nil, such as a nil pointer, slice or map, and Unmarshal reads them back as nil; a nil array item is an error. Integers outside the signed 64-bit range return an error.
- YAML writes nil as `null` and quotes strings, so values such as `"false"` and `"007"` keep their string type. JSON follows the `encoding/json/v2` defaults for nil maps and slices, writing `{}` and `[]`.

## Round-trip limits

- JSON decodes a number into a nil `any` as a `float64`. For example, `9007199254740993` becomes `9007199254740992`. To keep the integer exact, use an `int64` or `uint64` field within its range. Use `encoding/json/jsontext.Value` to preserve the original number for re-encoding.
- JSON follows the standard library's field selection rules. If two embedded fields share a name and neither takes precedence, JSON can omit both. Give them distinct `json` tags when both values matter.
- A custom marshaling method represents the entire value. This includes methods inherited by embedding: `struct { time.Time; Name string }` inherits the time encoder, so its `Name` is lost on a round trip. Use a named field such as `When time.Time` to serialize the timestamp and its sibling fields together.
- In a TOML document decoded into `any`, a local date, time or date-time becomes a string. Marshaling writes that string in quotes. A `time.Time` field uses `time.Local` for such literals and writes an offset date-time. A civil time skipped by a clock change returns an error when decoded into `time.Time`.
- TOML and YAML reject numeric overflow and nonzero floats that would round to zero. For an integer literal decoded into a float field, use a width that can represent its value exactly. Fractional values use the rounding of the target float type. Go times and durations have nanosecond precision. Convert a `time.Time` with a sub-minute UTC offset to UTC before marshaling.
- Decoding keeps values, and marshaling writes a fresh document. Comments, original quoting, key order and layout do not survive this process. YAML block strings retain their value, including whether the final content line ended in a newline.
- In CSV, pointer fields decode empty cells as `nil`, so a non-nil pointer to an empty string (`*string`) reads back as `nil`. Under the default `csv.EscapeFormulas` policy, text cells beginning with formula trigger characters are prefixed with `'`; set `WriterConfig.Formulas` to `csv.AllowFormulas` when lossless round-trips of such strings are required.

## YAML support

The YAML package reads nested mappings and sequences, flow collections, quoted and plain values, and literal or folded block scalars. Unsupported constructs return errors, including anchors, aliases, merge keys, explicit tags, complex keys, directives, multiple documents, and multiline plain or quoted scalars. Use `|` or `>` for multiline text.

Flow collections take time linear in their length, even on a single line. Implicit mapping keys must fit on one line within 1,024 Unicode characters, including quotes and escapes. Long string keys use a shorter spelling when needed. For block strings whose final line contains only spaces and has no line break, the reader preserves the actual ending. Two YAML Test Suite fixtures expect an additional newline. [JEF9/02](https://github.com/yaml/yaml-test-suite/tree/data/JEF9/02) · [L24T/01](https://github.com/yaml/yaml-test-suite/tree/data/L24T/01)

## Development

Run `make examples` for executable configuration and data examples. Run `GOWORK=off make check` for formatting, module metadata, vet, race tests and the 95% statement coverage check.
