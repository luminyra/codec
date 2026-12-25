package toml

import (
	"fmt"
	"strings"
	"testing"
	"time"
)

// TestErrorsHideValues decodes values that lack their quotes, or do not fit,
// into fields of every kind. The value may be a password, so no error shows
// any part of it.
func TestErrorsHideValues(t *testing.T) {
	type fields struct {
		Text  string            `toml:"text"`
		Bytes []byte            `toml:"bytes"`
		Bool  bool              `toml:"bool"`
		Small int8              `toml:"small"`
		Uint  uint8             `toml:"uint"`
		Float float32           `toml:"float"`
		Wait  time.Duration     `toml:"wait"`
		Time  time.Time         `toml:"time"`
		List  []string          `toml:"list"`
		Map   map[string]string `toml:"map"`
	}
	tests := []struct {
		name, value string
		secrets     []string // the parts that must not appear
	}{
		{"integer", "918273645546", []string{"918273645546"}},
		{"negative integer", "-918273645546", []string{"918273645546"}},
		{"grouped integer", "918_273_645", []string{"918_273_645", "918273645"}},
		{"long integer", "91827364554691827364554691", []string{"918273"}},
		{"hexadecimal", "0x5ec4e7ab", []string{"5ec4e7ab", "1590093739"}},
		{"long hexadecimal", "0x5ec4e7ab5ec4e7ab5ec4e7ab", []string{"5ec4e7ab"}},
		{"octal", "0o7651234", []string{"7651234", "2052764"}},
		{"float", "8273.6455", []string{"8273", "6455"}},
		{"exponent", "8273e40", []string{"8273", "8.273", "e+43", "e40"}},
		{"long exponent", "8273e4000", []string{"8273"}},
		{"date", "1987-06-05", []string{"1987", "06-05"}},
		{"impossible date", "1987-16-05", []string{"1987", "16-05"}},
		{"date-time", "1987-06-05T04:03:21Z", []string{"1987", "04:03"}},
		{"bad date-time", "1987-06-05T04:03:21Zsecret", []string{"1987", "secret"}},
		{"time", "04:03:21", []string{"04:03"}},
		{"word", "hunter2", []string{"hunter2"}},
		{"digits and letters", "9182hunter2", []string{"9182", "hunter2"}},
		{"address", "redis://:hunter2@cache:6379", []string{"hunter2", "redis"}},
		{"quoted", `"hunter2"`, []string{"hunter2"}},
		{"bad escape", `"hunter\q2"`, []string{"hunter", `\q`}},
		{"bad Unicode escape", `"\uhun7er2"`, []string{"hun7", "er2"}},
		{"unterminated", `"hunter2`, []string{"hunter2"}},
		{"text after a string", `"hunter2"9182`, []string{"hunter2", "9182"}},
	}
	for _, tt := range tests {
		for _, key := range []string{"text", "bytes", "bool", "small", "uint", "float", "wait", "time", "list", "map"} {
			for _, doc := range []string{
				fmt.Sprintf("%s = %s", key, tt.value),
				fmt.Sprintf("%s = [%s]", key, tt.value),
				fmt.Sprintf("%s = {name = %s}", key, tt.value),
			} {
				var v fields
				err := Unmarshal([]byte(doc), &v)
				if err == nil {
					continue
				}
				if !strings.Contains(err.Error(), "line 1") {
					t.Errorf("%s: %q does not name the line", tt.name, err)
				}
				for _, s := range tt.secrets {
					if strings.Contains(err.Error(), s) {
						t.Errorf("%s: %s: the error shows the value: %v", tt.name, doc, err)
					}
				}
			}
		}
		// The plain case that must fail for every unquoted value.
		if !strings.HasPrefix(tt.value, `"`) {
			var v fields
			if err := Unmarshal([]byte("text = "+tt.value), &v); err == nil {
				t.Errorf("%s: a string field takes %s without quotes", tt.name, tt.value)
			}
		}
	}
}

// TestErrorsSayWhatToWrite checks that an error without the value still tells
// how to mend it.
func TestErrorsSayWhatToWrite(t *testing.T) {
	for _, value := range []string{"918273645546", "8273.6455", "true"} {
		var v struct {
			Text string `toml:"text"`
		}
		err := Unmarshal([]byte("text = "+value), &v)
		if err == nil || !strings.Contains(err.Error(), "line 1: text: ") || !strings.HasSuffix(err.Error(), "; put the value in quotes") {
			t.Errorf("text = %s: %v", value, err)
		}
	}
}
