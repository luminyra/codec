package tree

import (
	"encoding"
	"errors"
	"fmt"
	"math"
	"math/big"
	"reflect"
	"strconv"
	"strings"
	"time"
)

var (
	textUnmarshalerType = reflect.TypeFor[encoding.TextUnmarshaler]()
	durationType        = reflect.TypeFor[time.Duration]()
	bytesType           = reflect.TypeFor[[]byte]()
	timeType            = reflect.TypeFor[time.Time]()
)

// textual reports whether a pointer to t implements encoding.TextUnmarshaler.
func textual(t reflect.Type) bool {
	return reflect.PointerTo(t).Implements(textUnmarshalerType)
}

// scalar reports whether t holds a single value parsed from text.
func scalar(t reflect.Type) bool {
	if textual(t) || t == durationType || t == bytesType {
		return true
	}
	switch t.Kind() {
	case reflect.String, reflect.Bool:
		return true
	}
	return isNumber(t)
}

// stringLike reports whether t takes a string value: a TOML string or a
// quoted YAML scalar never becomes a number or a bool.
func stringLike(t reflect.Type) bool {
	return t.Kind() == reflect.String || textual(t) || t == durationType || t == bytesType
}

func isNumber(t reflect.Type) bool {
	switch t.Kind() {
	case reflect.Int, reflect.Int8, reflect.Int16, reflect.Int32, reflect.Int64,
		reflect.Uint, reflect.Uint8, reflect.Uint16, reflect.Uint32, reflect.Uint64,
		reflect.Float32, reflect.Float64:
		return true
	}
	return false
}

// parseText parses s into v, whose type is scalar: an
// encoding.TextUnmarshaler, a time.Duration, raw []byte, a string, a bool or
// a decimal number. These are the rules github.com/luminyra/conf applies to
// environment variables. Its errors do not contain s.
func parseText(v reflect.Value, s string) error {
	t := v.Type()
	switch {
	case textual(t):
		p := reflect.New(t)
		if err := p.Interface().(encoding.TextUnmarshaler).UnmarshalText([]byte(s)); err != nil {
			if t == timeType { // its error quotes the text
				return errors.New("invalid time.Time; want a time such as 2006-01-02T15:04:05Z")
			}
			return fmt.Errorf("invalid %s: %w", t, err)
		}
		if t == timeType && !strings.HasSuffix(s, "Z") {
			// Time.UnmarshalText accepts and normalizes +05:60 and +24:00.
			// An otherwise valid RFC 3339 numeric offset ends in ±HH:MM.
			offset := s[len(s)-6:]
			if offset[1:3] > "23" || offset[4:] > "59" {
				return errors.New("invalid UTC offset")
			}
		}
		v.Set(p.Elem())
	case t == durationType:
		d, err := time.ParseDuration(s)
		if err != nil {
			return errors.New("invalid duration; want one such as 30s")
		}
		v.SetInt(int64(d))
	case t == bytesType:
		v.SetBytes([]byte(s))
	case t.Kind() == reflect.String:
		v.SetString(s)
	case t.Kind() == reflect.Bool:
		b, err := strconv.ParseBool(s)
		if err != nil {
			return errors.New("invalid bool; want true or false")
		}
		v.SetBool(b)
	case v.CanInt():
		n, err := strconv.ParseInt(s, 10, t.Bits())
		if err != nil {
			return numError(t, err)
		}
		v.SetInt(n)
	case v.CanUint():
		n, err := strconv.ParseUint(s, 10, t.Bits())
		if err != nil {
			return numError(t, err)
		}
		v.SetUint(n)
	default: // a float: scalar admits no other kind
		// YAML uses a leading dot for non-finite floating-point values.
		switch s {
		case ".inf", ".Inf", ".INF", "+.inf", "+.Inf", "+.INF":
			s = "+Inf"
		case "-.inf", "-.Inf", "-.INF":
			s = "-Inf"
		case ".nan", ".NaN", ".NAN":
			s = "NaN"
		}
		f, err := ParseFloat(s, t.Bits())
		if err != nil {
			return numError(t, err)
		}
		// A plain decimal integer should keep its value when the
		// configuration field requests a float instead.
		limit := float64(1 << 53)
		if t.Bits() == 32 {
			limit = 1 << 24
		}
		if math.Abs(f) >= limit {
			if integer, ok := new(big.Int).SetString(s, 10); ok {
				rounded, _ := new(big.Float).SetFloat64(f).Int(nil)
				if rounded.Cmp(integer) != 0 {
					return fmt.Errorf("integer cannot be represented exactly as %s", t)
				}
			}
		}
		v.SetFloat(f)
	}
	return nil
}

// ParseFloat also reports range loss when a nonzero literal rounds to zero.
func ParseFloat(s string, bits int) (float64, error) {
	f, err := strconv.ParseFloat(s, bits)
	if f != 0 || err != nil {
		return f, err
	}
	// Ignore nonzero digits in the exponent of an exact zero, e.g. -0e9.
	exp := "eE"
	if unsigned := strings.TrimLeft(s, "+-"); strings.HasPrefix(unsigned, "0x") || strings.HasPrefix(unsigned, "0X") {
		exp = "pP"
	}
	mantissa := s
	if i := strings.IndexAny(s, exp); i >= 0 {
		mantissa = s[:i]
	}
	if strings.ContainsAny(mantissa, "123456789abcdefABCDEF") {
		return 0, &strconv.NumError{Func: "ParseFloat", Num: s, Err: strconv.ErrRange}
	}
	return f, nil
}

func numError(t reflect.Type, err error) error {
	if errors.Is(err, strconv.ErrRange) {
		return fmt.Errorf("value out of range for %s", t)
	}
	return fmt.Errorf("invalid %s", t)
}
