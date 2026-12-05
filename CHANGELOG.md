# Changelog

## [Unreleased]

## [0.1.0] - 2026-12-05

### Added

- Strict JSON, TOML 1.0 and single-document YAML configuration decoders with a common `Unmarshal([]byte, any) error` signature, duration strings and unknown-field checks.
- Added `Marshal(v any) ([]byte, error)` to all three formats, with duration strings and examples for writing configuration files.
