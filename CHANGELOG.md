# Changelog

## [Unreleased]

## [proto 0.1.4] - 2026-12-29

Released as `proto/v0.1.4`.

### Dependencies

- [`proto`](https://github.com/luminyra/codec/compare/proto/v0.1.3...proto/v0.1.4) updates its Go module dependencies, including `codec v0.7.1`.

## [0.7.1] - 2026-12-27

Released as `v0.7.1`.

### Security

- TOML and YAML decoding errors no longer quote the value they are about. A password or key made of digits, such as `admin_token = 918273645546`, or one that starts like a date or a hexadecimal number, reached the error, and with it the log, when its quotes were missing: `cannot use the integer 918273645546 as string`. The error is now `line 1: admin_token: cannot use an integer as string; put the value in quotes`. Syntax errors, range errors and invalid escapes do not show the text either. The line and the key are still named, and so are keys that are unknown or defined twice. An error of a type's own `UnmarshalText` method is passed on as it is, so a type that holds a secret must not quote it.

## [0.7.0] - 2026-12-23

Released as `v0.7.0`.

### Added

- Added `github.com/luminyra/codec/csv` for safe tabular CSV and TSV encoding/decoding (`csv.Codec`, `csv.NewCodec`, `csv.Marshal`, `csv.Unmarshal`) and streaming typed reports (`csv.NewWriter[T]`, `csv.NewReader[T]`, `Reader.All`) using only the standard library. Includes `csv` struct tags (`-`, `omitempty`, `date`), embedded struct promotion, UTF-8 BOM emission and automatic stripping on read, default-safe spreadsheet formula injection protection (`EscapeFormulas`, `AllowFormulas`, `RejectFormulas`), configurable delimiters and strict header checks, `*csv.RowError` with row/line/column context, per-record byte limits (`MaxRowBytes`), row limits (`MaxRows`), and bounded allocation budgets.

### Fixed

- Parquet readers reject a file whose column chunks add up to more than the file, as when row groups share a chunk. `MaxBytes` counts rows only, so a 229 KB file with 2,000 row groups on one chunk was decompressed 2,000 times, allocating 49 GB in ten seconds.
- Avro: `New` reports a `ReaderSchema` in which a record that cannot be read is used again after a union that has another branch to offer. A pair of schemas counted as compatible once it had been looked at, so the mistake only showed when a value was decoded.

### Changed

- Parquet decompresses Snappy pages faster: 1.3 times for rows of a table and twice for repeated values. Data with few matches takes as long as before.

## [0.6.0] - 2026-12-20

Released as `v0.6.0`.

### Changed

- TOML and YAML decoding counts typed slice elements, arrays, map entries and new pointer targets against the same allocation budget as MessagePack and Avro: 64 times the document size, with a 1 MiB minimum. A 15 KB document can no longer fill hundreds of megabytes of wide structs; going past the budget returns an error matching `codec.ErrMalformed`.
- Avro also charges the generic values it builds before assignment against a budget of the same size, estimated from their heap cost. A 1 MiB array of one-field records no longer allocates over 400 MB; with the default `BudgetMultiplier` such dense input is rejected, and a larger multiplier accepts it.
- Parquet writers reject pages over 1 GiB instead of 2 GiB, the bound readers apply, so files with 1 to 2 GiB pages are no longer written and then unreadable.
- Parquet readers reject a file whose top-level columns share a name instead of using the last one.

### Fixed

- YAML parses a long single-line flow collection in linear time. A 1.8 MB `[{a: 1}, …]` line took about 5 seconds because every scalar rescanned the rest of the line.
- Parquet file metadata is bounded at 64 times its size, and empty Thrift structs no longer allocate a map each, so a 1 MiB footer cannot allocate tens of megabytes before the reader fails.
- Parquet bit-packed runs are read in place instead of being expanded up front into a slice 64 times their size.

## [proto 0.1.3] - 2026-12-19

Released as `proto/v0.1.3`.

### Changed

- proto requires codec v0.5.1.

## [0.5.1] - 2026-12-18

Released as `v0.5.1`.

- `codec.Decode` recognizes its own already-prefixed allocation-limit error by identity instead of by message text, so a codec error that merely starts with `codec: decode: ` is now wrapped like any other.

## [0.5.0] - 2026-12-16

Released as `v0.5.0`.

- `toml.Marshal` leaves out keys whose value is nil (a nil pointer, slice or map) instead of failing, so a configuration struct with unset optional sections encodes and reads back unchanged. A nil array item is still an error.
- The README presents TOML as the configuration format.

## [proto 0.1.2] - 2026-12-15

Released as `proto/v0.1.2`.

- Refresh the protobuf example and use the released codec with consistent decoding errors.

## [0.4.0] - 2026-12-15

Released as `v0.4.0`.

- Prefix codec.Decode failures consistently and configure the typed allocation multiplier with msgpack.UnmarshalWithBudget or avro.Config.BudgetMultiplier (default 64, minimum budget 1 MiB).

- Bound typed destination allocations in MessagePack and Avro and reject overflowing Avro time-micros values.

- Avro rejects zero-width arrays whose combined block counts would overflow the item limit.

## [0.3.0] - 2026-12-14

Released as `v0.3.0` and `proto/v0.1.1`.

This release requires a version of Luminyra errs with `errs.Sentinel`.

### Breaking

- **Breaking:** `parquet.NewWriter` returns `(*Writer[T], error)` and reports an unsupported row type, a nil `io.Writer` or an invalid `WriterConfig` at once, instead of from the first `Write` or `Close`. Callers check the error where they create the writer.

### Added

- Added `codec.ErrMalformed`, with the machine-readable code `CODEC_MALFORMED`. Every decoding error of the formats in this repository now matches either `ErrMalformed` (invalid or truncated input, a value that does not fit its field, input beyond a decoding limit) or `ErrUnsupportedType` (a Go type the format cannot hold, or a target that is not a non-nil pointer), so a consumer can tell bad data from programming errors with `errors.Is`. Only failures of the `io.ReaderAt` behind a Parquet reader match neither.
- Added `parquet.NewCodec` and `parquet.CodecConfig`, which set the writer configuration of `Marshal` and the `MaxBytes` bound of `Unmarshal`.
- Added `avro.Config.MaxCollection`, the item limit for arrays whose items occupy no bytes. Zero keeps 10,000.
- Added `codec.New`, which adapts a content type and a pair of marshal and unmarshal functions to `codec.Codec`.
- Added `codec.Decode[T]`, which decodes into a new `T` and returns it. For a pointer type it allocates the value it points to.
- Added `parquet.Reader.All`, an iterator over the remaining rows. It yields an error once and stops, and closes the reader when the loop ends or breaks.
- Added `avro.Union`, which names a union branch explicitly. As a value to encode it takes precedence over the automatic choice; as a decoding target it reports the branch read in `Type`.

### Changed

- `codec.ErrUnsupportedType` is created with `errs.Sentinel`, so it no longer records the stack and time of package initialization.
- **Behavior change:** `parquet.Codec.Unmarshal` fills at most the larger of 1 GiB and 64 times the file size, counting rows, pointer field values and the bytes of string and `[]byte` fields. A file whose row groups declare more rows than fit is rejected before decoding. Raise the bound with `parquet.NewCodec`, or read large files with `parquet.NewReader`, whose memory follows its batch.
- Parquet readers decompress one page of each column at a time and decode at most 1,024 values ahead of the rows, instead of decoding a whole row group first. A corrupt page therefore fails when `Read` reaches its rows, so `Read` may return rows before the error.
- **Behavior change:** Avro unions encode a value in the branch of its own Go type first (`double` for `float64`, `long` for `int64`, the record named like the struct, `bytes` for `[]byte`), then in the first branch that holds it without loss. Previously the first branch that accepted the value won, which rounded a `float64` to `float` and dropped struct fields missing from an earlier record branch. Decoding without a reader schema uses the branch the data was written in, and a reader union prefers a branch of the writer's type and full name to an earlier one that matches by promotion or short name.
- **Behavior change:** Avro maps have no fixed entry limit; a block cannot claim more entries than bytes remain. Previously maps beyond 10,000 entries could be written but not read. Arrays of zero-width items keep their limit, which `Marshal` now applies as well.
- Avro union field defaults may match any branch, as Avro 1.12 specifies; the first branch that matches holds the default.
- MessagePack decodes an integer into a float field when the field represents it exactly, as JavaScript encoders write whole numbers as integers.
- JSON `null` sets a `time.Duration` field to zero instead of returning an error.
- TOML and YAML errors start with `toml:` and `yaml:` like those of the other formats. Avro type errors when encoding now end with `codec: unsupported type`.
- `parquet.Codec.Marshal` accepts a pointer to a slice, as `Unmarshal` requires one.
- proto: decoding errors match `codec.ErrMalformed`, which requires codec v0.3.0. The module no longer imports an internal package of the root module, so a later root release cannot break a released proto version.
- MessagePack caches the fields of each struct type. TOML and YAML cache them too, which halves the time of decoding into structs.
- MessagePack, TOML, YAML, Avro and Parquet share one parser for struct tags, so names, `-`, options and duplicate fields follow the same rules in each format. The rules themselves are unchanged.
- Avro parses schemas with `encoding/json/jsontext`, like the rest of the module. A schema object with a duplicate member name, or invalid UTF-8, is now rejected.
- MessagePack writes map entries in the order of their encoded keys, so equal values always encode to the same bytes, which suits deduplication by payload.

### Fixed

- Parquet readers no longer expand an RLE run, a zero-width bit-packed run or a zero-width delta miniblock into memory for every value it repeats, which let a file of a few dozen bytes demand gigabytes. A dictionary of a zero-length type cannot declare more than one entry.
- Reading a `parquet.Reader` after `Close` returns an error instead of panicking.
- A Parquet `timestamp(nanosecond)` field outside 1677 to 2262, including the zero `time.Time`, returns an error from `Write` instead of storing a different instant. The writer no longer allocates a map for each timestamp.
- Avro rejects a struct with two fields of the same Avro name, as an `ErrUnsupportedType` error, instead of encoding the last one silently.
- Avro `time-millis` and `timestamp-nanos` values outside the range of their encoding return an error instead of writing data that cannot be read back or a different instant.
- Avro, TOML, YAML and the Parquet metadata reader limit nesting, so a deep or unclosed document returns an error instead of ending the process with a stack overflow. Avro, TOML and YAML allow 512 levels when decoding and encoding, as MessagePack does, which also stops cyclic Go values in Avro. Parquet metadata allows 32 levels of structs, lists, sets and maps together.
- Avro reports the field path of a decoding failure once, as `(field R.next > R.id at byte 4)`, instead of formatting the message again at every record. TOML and YAML render the key path only for errors, so decoding a valid deep document no longer builds a string per value.
- Parquet readers reject malformed files with an error instead of panicking: a delta encoding that cannot hold the column's physical type, a value count that differs from the defined entries, a delta block header of more than 4,096 values, and version 2 page levels longer than the page.
- Parquet readers allocate memory in proportion to the file. A column chunk must lie within the file size, a missing optional column stores nothing per row, a compressed page cannot claim more than Snappy (22:1) or Deflate (1032:1) can produce, and values declared by headers are no longer allocated before they are decoded.

## [proto 0.1.0] - 2026-12-09

Released as `proto/v0.1.0`.

### Added

- Added optional Protobuf binary and JSON codecs in the separate proto module.

## [0.2.0] - 2026-12-09

Released as `v0.2.0`. The proto module follows as `proto/v0.1.0`.

### Added

- Added the Codec interface, a media-type registry, strict configuration codecs and a lenient JSON codec for application data.
- Added a standard-library MessagePack implementation with binary values, extensions, timestamps and tagged Go structs.
- Added Avro records with writer/reader schema resolution, logical types and Confluent framing.
- Added standard-library Parquet row and streaming codecs with Snappy and Gzip compression. Readers accept dictionary, delta and byte-stream-split encodings and both data page versions from other writers.

### Changed

- Avro uses Luminyra coll to convert decoded collections.
- Avro models optional field defaults with Luminyra fp.

## [0.1.0] - 2026-12-05

### Added

- Strict JSON, TOML 1.0 and single-document YAML configuration decoders with a common `Unmarshal([]byte, any) error` signature, duration strings and unknown-field checks.
- Added `Marshal(v any) ([]byte, error)` to all three formats, with duration strings and examples for writing configuration files.
