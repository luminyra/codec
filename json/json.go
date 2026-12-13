// Package json encodes and decodes JSON configuration files.
//
// [Marshal] and [Unmarshal] use encoding/json/v2 and represent [time.Duration]
// as a string such as "30s". Unmarshal rejects unknown struct fields. Its
// signature fits github.com/luminyra/conf.
//
//	conf.File("app.json", json.Unmarshal)
package json

import (
	"encoding/json/jsontext"
	"encoding/json/v2"
	"errors"
	"fmt"
	"reflect"
	"time"

	"github.com/luminyra/codec"
	"github.com/luminyra/codec/internal/format"
)

// Codec reads and writes JSON configuration documents and rejects unknown fields.
var Codec = codec.New("application/json", Marshal, Unmarshal)

// Lenient reads and writes JSON data with string durations and ignores unknown fields.
var Lenient = codec.New("application/json", Marshal, func(data []byte, v any) error {
	return unmarshal(data, v, options, json.RejectUnknownMembers(false))
})

// Marshal encodes v as compact JSON. A [time.Duration] is encoded using
// its String method. A [time.Time] with a UTC offset containing seconds
// returns an error because RFC 3339 offsets have minute precision. Convert
// that time to UTC to encode the same instant. Other values follow the
// encoding/json/v2 rules, including json tags, custom marshalers and nil
// handling. Multiple promoted fields at the same depth can be omitted when
// they share a JSON name. Give them distinct names to encode both values.
//
// A Go type that JSON cannot represent, such as a channel, returns an error
// matching [codec.ErrUnsupportedType].
func Marshal(v any) ([]byte, error) {
	data, err := json.Marshal(v, options)
	return data, unsupported(err)
}

// Unmarshal decodes the JSON document data into the value v points to.
//
// Unmarshal follows the rules of encoding/json/v2, with two differences: a
// member that matches no field is an error, and a [time.Duration] is written
// as a string that [time.ParseDuration] accepts, such as "30s" or "1h30m", or
// as null for zero.
// Names match the json tags, or the Go field names, exactly; a type that
// implements [encoding.TextUnmarshaler] reads a string. Fields that data does
// not mention keep their values. Times and durations have nanosecond precision.
//
// A number decoded into a nil any becomes a float64 and can lose precision.
// Use an int64 or uint64 field for exact integers in its range, or a
// [jsontext.Value] to preserve the JSON number's original digits.
//
// A target that is not a non-nil pointer, or holds a type JSON cannot
// represent, returns an error matching [codec.ErrUnsupportedType]. Other
// errors match [codec.ErrMalformed].
func Unmarshal(data []byte, v any) error {
	return unmarshal(data, v, options)
}

func unmarshal(data []byte, v any, opts ...json.Options) error {
	if rv := reflect.ValueOf(v); rv.Kind() != reflect.Pointer || rv.IsNil() {
		return fmt.Errorf("json: decoding requires a non-nil pointer, got %T: %w", v, codec.ErrUnsupportedType)
	}
	return format.Malformed(unsupported(json.Unmarshal(data, v, opts...)))
}

// unsupported marks errors about a Go type that JSON cannot represent, which
// encoding/json/v2 reports without a JSON kind or an underlying error.
func unsupported(err error) error {
	if se, ok := errors.AsType[*json.SemanticError](err); ok && se.JSONKind == 0 && se.Err == nil {
		return fmt.Errorf("%w: %w", err, codec.ErrUnsupportedType)
	}
	return err
}

var options = json.JoinOptions(
	json.RejectUnknownMembers(true),
	json.WithMarshalers(json.JoinMarshalers(
		json.MarshalToFunc(func(enc *jsontext.Encoder, d time.Duration) error {
			return enc.WriteToken(jsontext.String(d.String()))
		}),
		json.MarshalToFunc(func(_ *jsontext.Encoder, t time.Time) error {
			if _, offset := t.Zone(); offset%60 != 0 {
				return errors.New("RFC 3339 UTC offset must be a whole number of minutes")
			}
			return errors.ErrUnsupported // Use the standard library's time encoder.
		}),
	)),
	json.WithUnmarshalers(json.UnmarshalFunc(func(data []byte, d *time.Duration) error {
		if string(data) == "null" {
			*d = 0 // as JSON null sets other values to zero
			return nil
		}
		var s string
		if err := json.Unmarshal(data, &s); err != nil {
			return err
		}
		parsed, err := time.ParseDuration(s)
		if err != nil {
			return err
		}
		*d = parsed
		return nil
	})),
)
