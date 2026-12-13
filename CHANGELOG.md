# Changelog

## [Unreleased]

This release requires a version of Luminyra errs with `errs.Sentinel`.

### Breaking

- **Breaking:** `parquet.NewWriter` returns `(*Writer[T], error)` and reports an unsupported row type, a nil `io.Writer` or an invalid `WriterConfig` at once, instead of from the first `Write` or `Close`. Callers check the error where they create the writer.

### Added

- Added `codec.ErrMalformed`, with the machine-readable code `CODEC_MALFORMED`. Every decoding error of the formats in this repository now matches either `ErrMalformed` (invalid or truncated input, a value that does not fit its field, input beyond a decoding limit) or `ErrUnsupportedType` (a Go type the format cannot hold, or a target that is not a non-nil pointer), so a consumer can tell bad data from programming errors with `errors.Is`. Only failures of the `io.ReaderAt` behind a Parquet reader match neither.
- Added `avro.Config.MaxCollection`, the item limit for arrays whose items occupy no bytes. Zero keeps 10,000.
- Added `codec.New`, which adapts a content type and a pair of marshal and unmarshal functions to `codec.Codec`.
- Added `codec.Decode[T]`, which decodes into a new `T` and returns it. For a pointer type it allocates the value it points to.
- Added `avro.Union`, which names a union branch explicitly. As a value to encode it takes precedence over the automatic choice; as a decoding target it reports the branch read in `Type`.

### Changed

- `codec.ErrUnsupportedType` is created with `errs.Sentinel`, so it no longer records the stack and time of package initialization.
- **Behavior change:** Avro unions encode a value in the branch of its own Go type first (`double` for `float64`, `long` for `int64`, the record named like the struct, `bytes` for `[]byte`), then in the first branch that holds it without loss. Previously the first branch that accepted the value won, which rounded a `float64` to `float` and dropped struct fields missing from an earlier record branch. Decoding without a reader schema uses the branch the data was written in, and a reader union prefers a branch of the writer's type and full name to an earlier one that matches by promotion or short name.
- **Behavior change:** Avro maps have no fixed entry limit; a block cannot claim more entries than bytes remain. Previously maps beyond 10,000 entries could be written but not read. Arrays of zero-width items keep their limit, which `Marshal` now applies as well.
- Avro union field defaults may match any branch, as Avro 1.12 specifies; the first branch that matches holds the default.
- MessagePack decodes an integer into a float field when the field represents it exactly, as JavaScript encoders write whole numbers as integers.
- JSON `null` sets a `time.Duration` field to zero instead of returning an error.
- TOML and YAML errors start with `toml:` and `yaml:` like those of the other formats. Avro type errors when encoding now end with `codec: unsupported type`.
- proto: decoding errors match `codec.ErrMalformed`, which requires the next root release. The module no longer imports an internal package of the root module, so a later root release cannot break a released proto version.
- MessagePack caches the fields of each struct type. TOML and YAML cache them too, which halves the time of decoding into structs.
- MessagePack, TOML, YAML, Avro and Parquet share one parser for struct tags, so names, `-`, options and duplicate fields follow the same rules in each format. The rules themselves are unchanged.
- Avro parses schemas with `encoding/json/jsontext`, like the rest of the module. A schema object with a duplicate member name, or invalid UTF-8, is now rejected.
- MessagePack writes map entries in the order of their encoded keys, so equal values always encode to the same bytes, which suits deduplication by payload.

### Fixed

- A Parquet `timestamp(nanosecond)` field outside 1677 to 2262, including the zero `time.Time`, returns an error from `Write` instead of storing a different instant. The writer no longer allocates a map for each timestamp.
- Avro rejects a struct with two fields of the same Avro name, as an `ErrUnsupportedType` error, instead of encoding the last one silently.
- Avro `time-millis` and `timestamp-nanos` values outside the range of their encoding return an error instead of writing data that cannot be read back or a different instant.
- Avro, TOML, YAML and the Parquet metadata reader limit nesting, so a deep or unclosed document returns an error instead of ending the process with a stack overflow. Avro, TOML and YAML allow 512 levels when decoding and encoding, as MessagePack does, which also stops cyclic Go values in Avro. Parquet metadata allows 32 levels of structs, lists, sets and maps together.
- Avro reports the field path of a decoding failure once, as `(field R.next > R.id at byte 4)`, instead of formatting the message again at every record. TOML and YAML render the key path only for errors, so decoding a valid deep document no longer builds a string per value.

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
