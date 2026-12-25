package yaml

import (
	"fmt"
	"strings"
	"testing"
	"time"
)

// TestErrorsHideValues decodes values that do not fit into fields of every
// kind. The value may be a password, so no error shows any part of it.
func TestErrorsHideValues(t *testing.T) {
	type fields struct {
		Any   any               `yaml:"any"`
		Text  string            `yaml:"text"`
		Bool  bool              `yaml:"bool"`
		Small int8              `yaml:"small"`
		Uint  uint8             `yaml:"uint"`
		Float float32           `yaml:"float"`
		Wait  time.Duration     `yaml:"wait"`
		Time  time.Time         `yaml:"time"`
		List  []int             `yaml:"list"`
		Map   map[string]string `yaml:"map"`
	}
	tests := []struct {
		name, value string
		secrets     []string // the parts that must not appear
	}{
		{"integer", "918273645546", []string{"918273645546"}},
		{"long integer", "91827364554691827364554691", []string{"918273"}},
		{"hexadecimal", "0x5ec4e7ab5ec4e7ab5ec4e7ab", []string{"5ec4e7ab"}},
		{"float", "8273.6455", []string{"8273", "6455"}},
		{"long exponent", "8273.0e4000", []string{"8273"}},
		{"date", "1987-06-05", []string{"1987", "06-05"}},
		{"bad offset", "1987-06-05T04:03:21+24:17", []string{"1987", "24:17"}},
		{"word", "hunter2", []string{"hunter2"}},
		{"address", "redis://:hunter2@cache:6379", []string{"hunter2", "redis"}},
		{"reserved character", "%hunter2", []string{"hunter2", "%"}},
		{"block header", "|hunter2", []string{"hunter2"}},
		{"colon", "hunter2: 9182", []string{"hunter2", "9182"}},
		{"quoted", `"hunter2"`, []string{"hunter2"}},
		{"bad escape", `"hunter\q2"`, []string{"hunter", `\q`}},
		{"bad Unicode escape", `"\uhun7er2"`, []string{"hun7", "er2"}},
		{"unterminated", `"hunter2`, []string{"hunter2"}},
		{"text after a string", `"hunter2"9182`, []string{"hunter2", "9182"}},
	}
	for _, tt := range tests {
		failed := false
		for _, key := range []string{"any", "text", "bool", "small", "uint", "float", "wait", "time", "list", "map"} {
			for _, doc := range []string{
				fmt.Sprintf("%s: %s", key, tt.value),
				fmt.Sprintf("%s: [%s]", key, tt.value),
				fmt.Sprintf("%s: {name: %s}", key, tt.value),
			} {
				var v fields
				err := Unmarshal([]byte(doc), &v)
				if err == nil {
					continue
				}
				failed = true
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
		if !failed {
			t.Errorf("%s: %s fits every field", tt.name, tt.value)
		}
	}
}
