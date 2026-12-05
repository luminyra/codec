# Changelog

## [Unreleased]

### Added

- Strict JSON and TOML 1.0 configuration decoders with a common `Unmarshal([]byte, any) error` signature, duration strings and unknown-field checks.
- Added `Marshal(v any) ([]byte, error)` to both formats, with duration strings and examples for writing configuration files.
