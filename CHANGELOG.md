# Changelog

## [Unreleased]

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
