<img align="right" src="https://images.luminyra.dev/luminyra/github/codec/logo.webp" alt="A coral hand-cranked printing press with brass rollers." width="96" height="96">

# codec

Read and write configuration files in Go 1.27 and later. Each format package provides `Marshal(v any) ([]byte, error)` and `Unmarshal(data []byte, v any) error` and uses only the standard library.

| Import | File format |
| --- | --- |
| `github.com/luminyra/codec/json` | Compact JSON via `encoding/json/v2`, with duration strings and strict unknown-field checks on read |
| `github.com/luminyra/codec/toml` | TOML 1.0, including dotted keys, arrays of tables, and date/time values |
| `github.com/luminyra/codec/yaml` | Single-document YAML configuration files |

<p align="center">
  <img src="https://images.luminyra.dev/luminyra/github/codec/cover.webp" alt="A colored-pencil drawing of a hand-cranked printing press feeding a sheet of paper between brass rollers." width="640">
</p>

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

## Encoding behavior

- All three packages encode a `time.Duration` as a string such as `"30s"`. Pass a pointer to the original Go type to recover typed values when reading.
- TOML and YAML sort mapping keys. They use the same field names and tags in both directions. Use `-` to skip a field or `,omitempty` to omit an empty field. When multiple fields map to the same key, the shallowest field takes precedence. A tie at that depth returns a marshal error.
- TOML and YAML write `[]byte` as UTF-8 text. A value implementing `encoding.TextMarshaler` can provide its own text, and `encoding.TextUnmarshaler` reads it back. TOML writes a `time.Time` as an offset date-time.
- TOML requires a table at the root and has no null value. Use `omitempty` on an optional pointer field to leave it out. Integers outside the signed 64-bit range return an error.
- YAML writes nil as `null` and quotes strings, so values such as `"false"` and `"007"` keep their string type. JSON follows the `encoding/json/v2` defaults for nil maps and slices, writing `{}` and `[]`.

## Round-trip limits

- JSON decodes a number into a nil `any` as a `float64`. For example, `9007199254740993` becomes `9007199254740992`. To keep the integer exact, use an `int64` or `uint64` field within its range. Use `encoding/json/jsontext.Value` to preserve the original number for re-encoding.
- JSON follows the standard library's field selection rules. If two embedded fields share a name and neither takes precedence, JSON can omit both. Give them distinct `json` tags when both values matter.
- A custom marshaling method represents the entire value. This includes methods inherited by embedding: `struct { time.Time; Name string }` inherits the time encoder, so its `Name` is lost on a round trip. Use a named field such as `When time.Time` to serialize the timestamp and its sibling fields together.
- In a TOML document decoded into `any`, a local date, time or date-time becomes a string. Marshaling writes that string in quotes. A `time.Time` field uses `time.Local` for such literals and writes an offset date-time. A civil time skipped by a clock change returns an error when decoded into `time.Time`.
- TOML and YAML reject numeric overflow and nonzero floats that would round to zero. For an integer literal decoded into a float field, use a width that can represent its value exactly. Fractional values use the rounding of the target float type. Go times and durations have nanosecond precision. Convert a `time.Time` with a sub-minute UTC offset to UTC before marshaling.
- Decoding keeps values, and marshaling writes a fresh document. Comments, original quoting, key order and layout do not survive this process. YAML block strings retain their value, including whether the final content line ended in a newline.

## YAML support

The YAML package reads nested mappings and sequences, flow collections, quoted and plain values, and literal or folded block scalars. Unsupported constructs return errors, including anchors, aliases, merge keys, explicit tags, complex keys, directives, multiple documents, and multiline plain or quoted scalars. Use `|` or `>` for multiline text.

Implicit mapping keys must fit on one line within 1,024 Unicode characters, including quotes and escapes. Long string keys use a shorter spelling when needed. For block strings whose final line contains only spaces and has no line break, the reader preserves the actual ending. Two YAML Test Suite fixtures expect an additional newline. [JEF9/02](https://github.com/yaml/yaml-test-suite/tree/data/JEF9/02) · [L24T/01](https://github.com/yaml/yaml-test-suite/tree/data/L24T/01)

## Development

Run `make examples` for executable examples of all three formats. Run `GOWORK=off make check` for formatting, module metadata, vet, race tests and the 95% statement coverage check.
