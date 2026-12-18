// Package codec defines encoders and decoders for configuration and data formats.
package codec

import (
	"errors"
	"fmt"
	"mime"
	"reflect"
	"strings"

	"github.com/luminyra/codec/internal/limit"
	"github.com/luminyra/errs"
)

// Codec encodes and decodes a single format. Its methods must be safe for concurrent use.
type Codec interface {
	// ContentType returns the MIME type used in HTTP and message headers.
	ContentType() string
	// Marshal encodes v.
	Marshal(v any) ([]byte, error)
	// Unmarshal decodes data into the value v points to.
	Unmarshal(data []byte, v any) error
}

// New returns a codec that reports contentType and delegates to marshal and
// unmarshal, which must be non-nil and safe for concurrent use. It adapts a
// format that this module does not provide to the Codec interface.
func New(contentType string, marshal func(v any) ([]byte, error), unmarshal func(data []byte, v any) error) Codec {
	return &funcs{contentType, marshal, unmarshal}
}

type funcs struct {
	contentType string
	marshal     func(any) ([]byte, error)
	unmarshal   func([]byte, any) error
}

func (f *funcs) ContentType() string                { return f.contentType }
func (f *funcs) Marshal(v any) ([]byte, error)      { return f.marshal(v) }
func (f *funcs) Unmarshal(data []byte, v any) error { return f.unmarshal(data, v) }

// Decode decodes data into a new value of type T. When T is a pointer type,
// Decode allocates the value it points to and returns the pointer, so
// Decode[*Order] and Decode[Order] both work. On error it returns the zero
// value of T and wraps the error of c.Unmarshal.
func Decode[T any](c Codec, data []byte) (T, error) {
	var v T
	if c == nil {
		return v, errors.New("codec: decode: nil codec")
	}
	var dst any = &v
	if t := reflect.TypeFor[T](); t.Kind() == reflect.Pointer {
		reflect.ValueOf(&v).Elem().Set(reflect.New(t.Elem()))
		dst = v
	}
	if err := c.Unmarshal(data, dst); err != nil {
		var zero T
		if errors.Is(err, limit.ErrExceeded) {
			return zero, err
		}
		return zero, fmt.Errorf("codec: decode: %w", err)
	}
	return v, nil
}

// ErrUnsupportedType indicates that a Go type is unsuitable for a format,
// whatever the data: for example a channel, or a decoding target that is not
// a non-nil pointer. It reports a programming error. Its machine-readable code
// is CODEC_UNSUPPORTED_TYPE.
var ErrUnsupportedType = errs.Sentinel("codec: unsupported type", errs.Code.Attr("CODEC_UNSUPPORTED_TYPE"))

// ErrMalformed indicates that the input of Unmarshal is at fault: it is not
// valid in the format, is truncated, exceeds a decoding limit of the format,
// or holds a value that does not fit the target, such as a string for an
// integer field or a field the target rejects. Every decoding error of the
// formats in this module matches either ErrMalformed or ErrUnsupportedType
// with [errors.Is], except a failure of the io.ReaderAt behind a Parquet
// reader. Its machine-readable code is CODEC_MALFORMED.
var ErrMalformed = errs.Sentinel("codec: malformed input", errs.Code.Attr("CODEC_MALFORMED"))

// Registry indexes codecs by media type. A registry is immutable after construction.
type Registry struct {
	byType   map[string]Codec
	fallback Codec
}

// NewRegistry indexes codecs and selects the first as the default. It returns
// an error for an empty list, an invalid media type or a duplicate media type.
func NewRegistry(codecs ...Codec) (*Registry, error) {
	if len(codecs) == 0 {
		return nil, errors.New("codec: registry requires at least one codec")
	}
	r := &Registry{byType: make(map[string]Codec, len(codecs)), fallback: codecs[0]}
	for _, c := range codecs {
		if c == nil {
			return nil, errors.New("codec: nil codec")
		}
		raw := c.ContentType()
		key, err := mediaType(raw)
		if err != nil {
			return nil, err
		}
		if _, exists := r.byType[key]; exists {
			return nil, fmt.Errorf("codec: duplicate media type %q", key)
		}
		r.byType[key] = c
	}
	return r, nil
}

// Lookup finds a codec by media type, ignoring case and MIME parameters.
func (r *Registry) Lookup(contentType string) (Codec, bool) {
	key, err := mediaType(contentType)
	if err != nil {
		return nil, false
	}
	c, ok := r.byType[key]
	return c, ok
}

// Default returns the first codec passed to NewRegistry.
func (r *Registry) Default() Codec {
	return r.fallback
}

func mediaType(raw string) (string, error) {
	base, _, _ := strings.Cut(raw, ";")
	name, _, err := mime.ParseMediaType(base)
	if err != nil || !strings.Contains(name, "/") {
		return "", fmt.Errorf("codec: invalid media type %q", raw)
	}
	return name, nil
}
